package main

// u05: the approval deadline an agent picks per request (approval_ttl), the
// human-set upper bound (MCPSettings.MaxApprovalHours), and resubmit_request,
// which queues the same command again as a new request after it expired.

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultMaxApprovalHours is the default upper bound of approval_ttl (7 days).
	defaultMaxApprovalHours = 168
	// maxMaxApprovalHours is the largest MaxApprovalHours accepted (30 days).
	maxMaxApprovalHours = 720
	// minApprovalTTL is the shortest approval_ttl accepted.
	minApprovalTTL = 5 * time.Minute
)

// approvalTTLChoices are the values the tool description offers.
var approvalTTLChoices = []string{"1h", "8h", "24h", "7d"}

// parseApprovalTTL reads approval_ttl: a Go duration ("90m", "8h") or whole
// days ("7d"). Empty means "not given" (0, nil).
func parseApprovalTTL(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	var ttl time.Duration
	if days, ok := strings.CutSuffix(value, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 || n > maxMaxApprovalHours/24 {
			return 0, fmt.Errorf("approval_ttl %q: use a duration such as 1h, 8h, 24h or 7d", value)
		}
		ttl = time.Duration(n) * 24 * time.Hour
	} else {
		d, err := time.ParseDuration(value)
		if err != nil {
			return 0, fmt.Errorf("approval_ttl %q: use a duration such as 1h, 8h, 24h or 7d", value)
		}
		ttl = d
	}
	if ttl < minApprovalTTL {
		return 0, fmt.Errorf("approval_ttl must be at least %s", minApprovalTTL)
	}
	return ttl, nil
}

// maxApprovalTTL is the human-set upper bound of approval_ttl.
func (a *App) maxApprovalTTL() time.Duration {
	a.mu.RLock()
	hours := a.mcp.MaxApprovalHours
	a.mu.RUnlock()
	return time.Duration(normalizeMaxApprovalHours(hours)) * time.Hour
}

func normalizeMaxApprovalHours(hours int) int {
	if hours <= 0 {
		return defaultMaxApprovalHours
	}
	return min(hours, maxMaxApprovalHours)
}

// effectiveApprovalTTL turns the agent's request (0 = not given) into the
// TTL used: the default pendingRequestTTL when not given, capped by the
// upper bound. capped reports that the agent's (or the default) value was
// shortened.
func (a *App) effectiveApprovalTTL(requested time.Duration) (ttl time.Duration, capped bool) {
	limit := a.maxApprovalTTL()
	ttl = requested
	if ttl <= 0 {
		ttl = pendingRequestTTL
	}
	if ttl > limit {
		return limit, requested > 0
	}
	return ttl, false
}

// setApprovalTTL sets a pending request's deadline to its request time + ttl.
func setApprovalTTL(req *CommandRequest, ttl time.Duration) {
	if req.Status != statePending || ttl <= 0 {
		return
	}
	at, err := time.Parse(time.RFC3339, req.RequestedAt)
	if err != nil {
		at = time.Now()
	}
	req.ExpiresAt = at.Add(ttl).Format(time.RFC3339)
}

// expireOverdueIDs expires the given requests that are past their deadline,
// so a status read never reports pending for a request that already lapsed
// (the background sweeper only runs every expirySweepInterval).
func (a *App) expireOverdueIDs(ids []string) {
	now := a.clock()
	var overdue []string
	a.mu.RLock()
	for _, id := range ids {
		for _, req := range a.requests {
			if req.ID == id {
				if req.Status == statePending && !now.Before(requestExpiresAt(req)) {
					overdue = append(overdue, id)
				}
				break
			}
		}
	}
	a.mu.RUnlock()
	for _, id := range overdue {
		a.expireRequest(id)
	}
}

// earliestPendingExpiry is the nearest deadline among the pending ids (zero
// when none is pending).
func (a *App) earliestPendingExpiry(ids []string) time.Time {
	var earliest time.Time
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, id := range ids {
		for _, req := range a.requests {
			if req.ID != id {
				continue
			}
			if req.Status == statePending {
				if at := requestExpiresAt(req); !at.IsZero() && (earliest.IsZero() || at.Before(earliest)) {
					earliest = at
				}
			}
			break
		}
	}
	return earliest
}

// resubmittableStates are the final states resubmit_request accepts: the
// request never ran to completion and no human turned it down. rejected is
// left out on purpose: the human said no, so the agent asks anew
// (execute_command) with a reason instead of replaying the same request.
var resubmittableStates = []string{stateExpired, stateWithdrawn, stateInterrupted, stateFailed, stateAutoFailed}

type resubmitArgs struct {
	RequestID   string `json:"request_id"`
	ApprovalTTL string `json:"approval_ttl"`
	Reason      string `json:"reason"`
	AgentName   string `json:"agent_name"`
}

// findLiveResubmission returns the pending request already resubmitted from
// origID, so a retried resubmit_request does not queue a second copy.
func (a *App) findLiveResubmission(origID string) (CommandRequest, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, req := range a.requests {
		if req.ResubmittedFrom == origID && req.Status == statePending {
			return req, true
		}
	}
	return CommandRequest{}, false
}

// loadRequestAnywhere finds a request in memory, then in SQLite.
func (a *App) loadRequestAnywhere(id string) (CommandRequest, bool) {
	if req, ok := a.findRequest(id); ok {
		return req, true
	}
	if a.store == nil {
		return CommandRequest{}, false
	}
	req, ok, err := a.store.loadCommandRequest(id)
	return req, err == nil && ok
}

var errResubmitConnGone = errors.New("connection gone")

// resubmitRequestTool queues the command of an expired (or otherwise
// unfinished) request again as a new pending request. It always goes to the
// human approval queue (never approval bypass) and returns the new request
// with resubmitted_from = the original ID.
func (a *App) resubmitRequestTool(caller mcpCaller, args resubmitArgs) (any, *rpcError) {
	origID := strings.TrimSpace(args.RequestID)
	if origID == "" {
		return nil, invalidParams("request_id is required")
	}
	requested, err := parseApprovalTTL(args.ApprovalTTL)
	if err != nil {
		return nil, invalidParams(err.Error())
	}
	// With an agent token a different agent_name is replaced by the token's
	// name with a warning (u08); a resubmission always waits for a human.
	agentName, warning := resolveTokenAgentName(caller, args.AgentName)
	result, rpcErr := a.resubmitRequestAs(caller, args, origID, requested, agentName)
	return withToolWarning(result, warning), rpcErr
}

func (a *App) resubmitRequestAs(caller mcpCaller, args resubmitArgs, origID string, requested time.Duration, agentName string) (any, *rpcError) {

	// Serialize resubmissions of one request so a retry cannot queue twice.
	unlock := a.mcpRuntime.lockKey("resubmit\x00" + origID)
	defer unlock()

	a.expireOverdueIDs([]string{origID})
	orig, ok := a.loadRequestAnywhere(origID)
	// Another agent's request (agent token) or any AI session line answers
	// not_found, exactly like an unknown ID (N12, REQ-016 §2.1).
	if !ok || (caller.Agent != "" && orig.RequestedBy != caller.Agent) || a.isAISessionLine(orig) {
		return toolError("not_found", "request not found", nil), nil
	}
	if caller.Agent == "" {
		// The shared token (or none) names the agent; it must be the owner,
		// and an agent with its own token must use it (N14).
		if agentName == "" {
			return nil, invalidParams("agent_name is required")
		}
		if agentName != orig.RequestedBy {
			return toolError("not_found", "request not found", nil), nil
		}
		if a.agentHasToken(agentName) {
			return toolError("unauthorized_bypass", "this agent_name has its own agent token; authenticate with that token", nil), nil
		}
	}

	if existing, ok := a.findLiveResubmission(origID); ok {
		out := requestView(existing, false)
		out["resubmitted_from"] = origID
		out["deduplicated"] = true
		out["next_action"] = "call get_request_status with this request_id and wait_seconds to receive the result"
		return toolResult(out, false), nil
	}
	if !slices.Contains(resubmittableStates, orig.Status) {
		return toolError("not_resubmittable",
			fmt.Sprintf("state %s cannot be resubmitted (only %s); for a rejected request ask again with execute_command and a reason", orig.Status, strings.Join(resubmittableStates, " / ")),
			map[string]any{"state": orig.Status}), nil
	}

	if orig.Transfer != nil {
		// A file transfer (u04) is not a command: its summary line must not
		// be queued as one, and a put_file's bytes are not kept after it ends.
		return toolError("not_resubmittable",
			"file transfers cannot be resubmitted; call put_file / get_file again",
			map[string]any{"state": orig.Status}), nil
	}
	conn, err := a.resubmitTarget(orig)
	if err != nil {
		return toolError("host_not_found", "the connection of the original request no longer exists; use list_hosts and execute_command", nil), nil
	}
	if conn.connectionType() == "Serial" {
		return toolError("serial_not_supported", "serial connections are interactive-only; not executable via MCP", nil), nil
	}
	if adbUploadDirective(conn, orig.Command) {
		// adb_install / adb_push with sent bytes: like put_file, the bytes
		// are not kept long enough to replay them (u05 x adb).
		return toolError("not_resubmittable",
			"adb_install / adb_push with apk_base64 / content_base64 cannot be resubmitted; call the tool again with the content",
			map[string]any{"state": orig.Status}), nil
	}

	if requested <= 0 {
		// Not given: the same approval time as the original request.
		requested = originalApprovalTTL(orig)
	}
	ttl, capped := a.effectiveApprovalTTL(requested)
	reason := orig.Reason
	if r := strings.TrimSpace(args.Reason); r != "" {
		reason = r
	}
	req := newCommandRequest(conn, orig.Command, reason, orig.RequestedBy, classifyRiskFor(conn, orig.Command), statePending)
	req.TimeoutSeconds = orig.TimeoutSeconds
	req.ResubmittedFrom = orig.ID
	// Keep execute_command's redact patterns (u04): the copy must not show
	// what the original would have masked.
	req.Redact = append([]string(nil), orig.Redact...)
	// And the agent's title and purpose (u07), so the approver recognises it.
	req.Title, req.Purpose = orig.Title, orig.Purpose
	setApprovalTTL(&req, ttl)
	if err := a.recordCommandRequest(req); err != nil {
		return toolError("storage", err.Error(), nil), nil
	}
	out := a.withQueuePosition(executeView(req), req)
	out["resubmitted_from"] = orig.ID
	out["original_state"] = orig.Status
	if capped {
		out["notice"] = fmt.Sprintf("approval_ttl was capped at the maximum set by the human (%s)", ttl)
	}
	return toolResult(out, false), nil
}

// originalApprovalTTL is how long orig was allowed to wait (0 if unknown).
func originalApprovalTTL(orig CommandRequest) time.Duration {
	from, err1 := time.Parse(time.RFC3339, orig.RequestedAt)
	to, err2 := time.Parse(time.RFC3339, orig.ExpiresAt)
	if err1 != nil || err2 != nil || !to.After(from) {
		return 0
	}
	return to.Sub(from)
}

// resubmitTarget resolves the connection of orig by ID (then by name for
// rows without one). A connection whose target changed since is refused at
// approval time as usual (target_changed), so the new request records the
// current target.
func (a *App) resubmitTarget(orig CommandRequest) (Connection, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, conn := range a.conns {
		if orig.ConnectionID != "" && conn.ID == orig.ConnectionID {
			return conn, nil
		}
	}
	if orig.ConnectionID == "" {
		for _, conn := range a.conns {
			if conn.Name == orig.Host {
				return conn, nil
			}
		}
	}
	return Connection{}, errResubmitConnGone
}
