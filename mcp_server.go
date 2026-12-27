package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const latestProtocolVersion = "2025-06-18"

var supportedProtocolVersions = []string{"2025-06-18", "2025-03-26"}

const (
	maxClientRequestIDLen = 200
	maxCandidates         = 10
	// get_command_history limit (also used by Store.loadCommandHistory).
	defaultHistoryLimit   = 20
	maxHistoryLimit       = 500
	outputTruncatedMarker = "[ssh-gete: output truncated]"
)

// requestStates are the state codes agents may filter on (§5.3).
var requestStates = []string{
	statePending, stateRunning, stateSucceeded, stateFailed, stateRejected, stateExpired, stateWithdrawn,
	stateInterrupted, stateAutoRunning, stateAutoSucceeded, stateAutoFailed,
}

// finalRequestStates are the terminal states: a request in one of them will
// not change again, so an agent stops polling (u02). requestIsFinal agrees.
var finalRequestStates = []string{
	stateSucceeded, stateFailed, stateRejected, stateExpired, stateWithdrawn,
	stateInterrupted, stateAutoSucceeded, stateAutoFailed,
}

// mcpStatusMaxWait caps get_request_status's long-poll (u02). Many MCP
// clients cut a tool call off at about 60 s, so a 60 s wait raced their
// timeout; longer requests are rounded down, not refused. It is a var only
// so a test can shorten it to prove the real wait is capped.
var mcpStatusMaxWait = 45

var errorKinds = append([]string{"connect", "auth", "credential_unavailable", "hostkey", "hostkey_unknown", "timeout", "exit_nonzero", "canceled",
	"file_exists", "file_too_large", "content_unavailable", "transfer"}, adbErrorKinds...)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func rpcErrorResponse(id json.RawMessage, code int, message string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message}}
}

func invalidParams(message string) *rpcError {
	return &rpcError{Code: -32602, Message: message}
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type executeCommandArgs struct {
	Host      string `json:"host"`
	Command   string `json:"command"`
	Reason    string `json:"reason"`
	AgentName string `json:"agent_name"`
	// RequestedBy is the pre-v1 name of agent_name.
	RequestedBy     string `json:"requested_by"`
	ClientRequestID string `json:"client_request_id"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
	ForceQueue      bool   `json:"force_queue"`
	// Redact is RE2 patterns masked in stdout/stderr before storing (u04).
	Redact []string `json:"redact"`
	// ApprovalTTL is how long a queued request waits for approval (u05):
	// "1h", "8h", "24h", "7d", ... capped by MaxApprovalHours.
	ApprovalTTL string `json:"approval_ttl"`
	// Title (件名) and Purpose (用途) label the request for the approver (u07).
	Title   string `json:"title"`
	Purpose string `json:"purpose"`
}

type listHostsArgs struct {
	ConnectedOnly bool   `json:"connected_only"`
	Tag           string `json:"tag"`
}

type requestStatusArgs struct {
	RequestIDs    []string `json:"request_ids"`
	WaitSeconds   int      `json:"wait_seconds"`
	IncludeOutput *bool    `json:"include_output"`
}

type historyArgs struct {
	Host            string `json:"host"`
	ClientRequestID string `json:"client_request_id"`
	State           string `json:"state"`
	AgentName       string `json:"agent_name"`
	Limit           int    `json:"limit"`
	AllAgents       bool   `json:"all_agents"`
}

func (a *App) handleMCP(w http.ResponseWriter, r *http.Request, settings MCPSettings, token string) {
	if r.Method != http.MethodPost {
		// Stateless Streamable HTTP: no server-initiated SSE stream.
		w.Header().Set("Allow", "POST, OPTIONS")
		writeJSON(w, http.StatusMethodNotAllowed, rpcErrorResponse(nil, -32600, "POST only"))
		return
	}
	caller, ok := a.authenticateMCP(r, settings, token)
	if !ok {
		a.writeMCPUnauthorized(w, r, settings)
		return
	}
	a.rememberMCPAgent(r)
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !slices.Contains(supportedProtocolVersions, v) {
		writeJSON(w, http.StatusBadRequest, rpcErrorResponse(nil, -32600, "unsupported MCP-Protocol-Version: "+v))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, int64(settings.MaxBodyKB)*1024)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, rpcErrorResponse(nil, -32600, "request too large"))
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' {
		writeJSON(w, http.StatusBadRequest, rpcErrorResponse(nil, -32600, "JSON-RPC batch is not supported"))
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, rpcErrorResponse(nil, -32700, "invalid json"))
		return
	}
	if len(req.ID) == 0 || (req.Method == "" && isRPCResponse(body)) {
		// Notifications and client responses (id with result or error, no
		// method) get no JSON-RPC reply.
		// notifications/cancelled is not handled: a dropped HTTP request is
		// the cancellation signal.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, rpcErrorResponse(req.ID, -32600, "invalid request"))
		return
	}

	// r.Context() ends when the client disconnects; tools treat that as
	// cancellation.
	result, rpcErr := a.dispatchMCP(r.Context(), caller, req)
	writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

// isRPCResponse reports a JSON-RPC response object: it carries result or
// error instead of method.
func isRPCResponse(body []byte) bool {
	var probe map[string]json.RawMessage
	if json.Unmarshal(body, &probe) != nil {
		return false
	}
	_, hasResult := probe["result"]
	_, hasError := probe["error"]
	return hasResult || hasError
}

func (a *App) handleAudit(w http.ResponseWriter, r *http.Request, settings MCPSettings, token string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, rpcErrorResponse(nil, -32600, "GET only"))
		return
	}
	caller, ok := a.authenticateMCP(r, settings, token)
	if !ok {
		a.writeMCPUnauthorized(w, r, settings)
		return
	}
	limit := 100
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = min(v, 500)
	}
	a.mu.RLock()
	var requests []CommandRequest
	for _, req := range a.requests {
		if len(requests) >= limit {
			break
		}
		// An agent token sees only its own agent's requests, as in
		// get_request_status (N12).
		if caller.Agent != "" && req.RequestedBy != caller.Agent {
			continue
		}
		requests = append(requests, req)
	}
	agents := a.connectedAgentsLocked()
	a.mu.RUnlock()
	// The listener is reachable by agents: answer in the agent-facing shape
	// of get_request_status (requestView), which withholds the SSH login
	// user, the connection ID, the target address and the local error
	// detail (N13).
	views := make([]map[string]any, 0, len(requests))
	for _, req := range requests {
		views = append(views, requestView(req, true))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"requests":         views,
		"connected_agents": agents,
	})
}

// rememberMCPAgent tracks recently active clients for the status display.
// It runs after authentication and is bounded so it cannot grow without limit.
func (a *App) rememberMCPAgent(r *http.Request) {
	key := r.Header.Get("User-Agent")
	if len(key) > 200 {
		key = key[:200]
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		key = host + " " + key
	}
	now := time.Now()
	cutoff := now.Add(-5 * time.Minute)
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, seen := range a.mcpAgents {
		if seen.Before(cutoff) {
			delete(a.mcpAgents, k)
		}
	}
	if _, known := a.mcpAgents[key]; known || len(a.mcpAgents) < maxMCPAgents {
		a.mcpAgents[key] = now
	}
	a.mcp.ConnectedAgents = a.connectedAgentsLocked()
}

func (a *App) dispatchMCP(ctx context.Context, caller mcpCaller, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		protocolVersion := latestProtocolVersion
		var params initializeParams
		if err := json.Unmarshal(req.Params, &params); err == nil && slices.Contains(supportedProtocolVersions, params.ProtocolVersion) {
			protocolVersion = params.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    appName,
				"version": appVersion,
			},
			"instructions": "ssh-gete は人間の承認を挟む SSH ゲートウェイです。execute_command は原則として承認キューに入り、結果は get_request_status(request_ids, wait_seconds) で待って取得します。再送には同じ client_request_id を付けてください。承認待ちの期限は approval_ttl（1h / 8h / 24h / 7d など）で選べ、期限切れ（state=expired）の要求は resubmit_request で同じ内容のまま出し直せます。cd や環境変数を保ったまま複数の行を順に送るときは、open_session / send_line / read_output / close_session（AI 専用セッション。人が「AI セッション」→「設定」で有効にしたときだけ使えます。list_hosts の ai_session_available で確認できます）を使います。接続先に作業フォルダ・PATH・環境変数が登録されていれば（list_hosts の cwd / path_prepend / env_names）自動で適用されるので、毎回 cd や export PATH=... を前に付ける必要はありません。トークンを作り直した直後も、前のトークンは設定の猶予（既定10分）の間だけ使えます。401 になったときは応答の error.data.reason（missing_token / malformed_header / token_mismatch / token_rotated / token_revoked）と port を人に伝え、設定画面の「Claude Code に登録するコマンド」で登録し直してもらってください。ファイルの受け渡しは base64 をコマンドに貼り込まず、put_file / get_file（SFTP。必ず人間の承認を通ります）を使ってください。出力に秘密が出るコマンドは execute_command の redact で伏せられます。",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": mcpTools()}, nil
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, invalidParams("invalid tool params")
		}
		if len(params.Arguments) == 0 || string(params.Arguments) == "null" {
			params.Arguments = json.RawMessage(`{}`)
		}
		return a.callMCPTool(ctx, caller, params)
	default:
		return nil, &rpcError{Code: -32601, Message: "method not found"}
	}
}

// decodeToolArgs enforces additionalProperties:false: unknown fields and
// wrong types are JSON-RPC invalid params, not tool errors.
func decodeToolArgs(raw json.RawMessage, into any) *rpcError {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return invalidParams("invalid arguments: " + err.Error())
	}
	if decoder.More() {
		return invalidParams("invalid arguments: trailing data")
	}
	return nil
}

func (a *App) callMCPTool(ctx context.Context, caller mcpCaller, params toolCallParams) (any, *rpcError) {
	switch params.Name {
	case "list_hosts":
		var args listHostsArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return toolResult(map[string]any{"hosts": a.listHostsForAgent(args)}, false), nil
	case "get_command_history":
		var args historyArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return a.commandHistoryTool(caller, args)
	case "get_request_status":
		var args requestStatusArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return a.requestStatusTool(ctx, caller, args)
	case "resubmit_request":
		var args resubmitArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return a.resubmitRequestTool(caller, args)
	case "execute_command", "request_command_execution":
		var args executeCommandArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return a.executeCommandTool(ctx, caller, args)
	case "put_file":
		var args putFileArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return a.putFileTool(caller, args)
	case "get_file":
		var args getFileArgs
		if err := decodeToolArgs(params.Arguments, &args); err != nil {
			return nil, err
		}
		return a.getFileTool(caller, args)
	case "adb_devices", "adb_install", "adb_uninstall", "adb_push", "adb_pull", "adb_screencap", "adb_logcat", "adb_fetch_artifact":
		return a.callADBTool(ctx, caller, params)
	default:
		if result, rpcErr, handled := a.callAISessionTool(ctx, caller, params); handled { // REQ-016
			return result, rpcErr
		}
		return nil, invalidParams("unknown tool: " + params.Name)
	}
}

// listHostsForAgent returns the connections with their live state. Serial
// rows carry only name/type/executable/in_use: no host, port, credential or
// fingerprint ever leaves through MCP.
func (a *App) listHostsForAgent(args listHostsArgs) []map[string]any {
	a.mu.RLock()
	conns := cloneConnections(a.conns)
	pending := map[string]int{}
	inflight := map[string]int{}
	inflightSince := map[string]string{}
	for _, req := range a.requests {
		if req.ConnectionID == "" {
			continue
		}
		switch req.Status {
		case statePending:
			pending[req.ConnectionID]++
		case stateRunning, stateAutoRunning:
			inflight[req.ConnectionID]++
			// RFC3339 in one zone sorts lexically.
			if since := inflightSince[req.ConnectionID]; since == "" || (req.DecidedAt != "" && req.DecidedAt < since) {
				inflightSince[req.ConnectionID] = req.DecidedAt
			}
		}
	}
	a.mu.RUnlock()
	// terminalRuntime takes termMu; a.mu is released first (§5.0). It is
	// the same per-connection view the sidebar's SessionSummary is built from.
	terminals := a.terminalRuntime()
	tag := strings.TrimSpace(args.Tag)
	// The AI session switch is read once, outside a.mu (u10).
	aiSettings := a.aiMgr().Settings()

	hosts := make([]map[string]any, 0, len(conns))
	for _, conn := range conns {
		if tag != "" && !slices.ContainsFunc(conn.Tags, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), tag) }) {
			continue
		}
		if conn.connectionType() == "Serial" {
			inUse := terminals[conn.ID].Open > 0
			if args.ConnectedOnly && !inUse {
				continue
			}
			hosts = append(hosts, map[string]any{
				"name":       conn.Name,
				"type":       "serial",
				"executable": false,
				"in_use":     inUse,
			})
			continue
		}
		if conn.isADB() {
			if args.ConnectedOnly && inflight[conn.ID] == 0 {
				continue
			}
			hosts = append(hosts, adbHostEntry(conn, inflight[conn.ID], pending[conn.ID]))
			continue
		}
		rt := terminals[conn.ID]
		connected := rt.Open > 0 || inflight[conn.ID] > 0
		if args.ConnectedOnly && !connected {
			continue
		}
		tags := conn.Tags
		if tags == nil {
			tags = []string{}
		}
		entry := map[string]any{
			"name":              conn.Name,
			"type":              "ssh",
			"executable":        true,
			"tags":              tags,
			"description":       conn.Description,
			"connected":         connected,
			"open_terminals":    rt.Open,
			"inflight":          inflight[conn.ID],
			"pending_approvals": pending[conn.ID],
			// u10: where commands start and what is already on PATH, so
			// the agent need not prefix cd / export to every command.
			// Env values are not returned (they may be secrets).
			"cwd":                  conn.WorkDir,
			"path_prepend":         nonNilStrings(conn.PathPrepend),
			"env_names":            connEnvNames(conn),
			"ai_session_available": aiSettings.Enabled,
			"ai_session_shell":     aiSettings.Enabled && slices.Contains(aiSettings.ShellConnIDs, conn.ID),
		}
		// connected_since is the earliest open tab (SessionSummary's
		// ConnectedSince); without tabs, the earliest running command.
		switch {
		case !rt.Since.IsZero():
			entry["connected_since"] = rt.Since.Format(time.RFC3339)
		case inflightSince[conn.ID] != "":
			entry["connected_since"] = inflightSince[conn.ID]
		}
		hosts = append(hosts, entry)
	}
	return hosts
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func (a *App) executeCommandTool(ctx context.Context, caller mcpCaller, args executeCommandArgs) (any, *rpcError) {
	args.Host = strings.TrimSpace(args.Host)
	args.Command = strings.TrimSpace(args.Command)
	args.ClientRequestID = strings.TrimSpace(args.ClientRequestID)
	if args.Host == "" || args.Command == "" {
		return nil, invalidParams("host and command are required")
	}
	if len(args.ClientRequestID) > maxClientRequestIDLen {
		return nil, invalidParams(fmt.Sprintf("client_request_id must be at most %d bytes", maxClientRequestIDLen))
	}
	if args.TimeoutSeconds < 0 || args.TimeoutSeconds > 3600 {
		return nil, invalidParams("timeout_seconds must be 1-3600")
	}
	if err := validateRedactPatterns(args.Redact); err != nil {
		return nil, invalidParams(err.Error())
	}
	if _, ttlErr := parseApprovalTTL(args.ApprovalTTL); ttlErr != nil {
		return nil, invalidParams(ttlErr.Error())
	}
	labels, err := normalizeRequestLabels(args.Title, args.Purpose)
	if err != nil {
		return nil, invalidParams(err.Error())
	}
	args.Title, args.Purpose = labels.Title, labels.Purpose
	agentName, warning := resolveTokenAgentName(caller, commandAgentName(args))
	if warning != "" {
		// u08: the token, not the self-declared name, identifies the agent.
		// The request goes on under the token's name, but a mismatch is
		// never approval-bypassed: it is queued for a human, who sees it.
		args.ForceQueue = true
		result, rpcErr := a.executeCommandToolAs(ctx, caller, args, agentName)
		if newlyQueued(result) {
			warning += "; because of the mismatch the request was queued for human approval (no approval bypass)"
		}
		return withToolWarning(result, warning), rpcErr
	}
	return a.executeCommandToolAs(ctx, caller, args, agentName)
}

// resolveTokenAgentName applies the agent token's name (u08). With an agent
// token, an empty agent_name becomes the token's name, and a different one is
// overwritten by it with a warning instead of an error. Without an agent
// token (shared token or none) the declared name is kept as is.
func resolveTokenAgentName(caller mcpCaller, declared string) (name string, warning string) {
	declared = strings.TrimSpace(declared)
	if caller.Agent == "" || declared == "" || declared == caller.Agent {
		if caller.Agent != "" {
			return caller.Agent, ""
		}
		return declared, ""
	}
	return caller.Agent, fmt.Sprintf("agent_name %q does not match the agent token; used the token's name %q instead (omit agent_name or set it to %q)",
		declared, caller.Agent, caller.Agent)
}

// newlyQueued reports whether an execute_command result (with ForceQueue)
// created a new pending request: not an error and not a deduplicated answer
// for an earlier client_request_id, which may have run without approval.
func newlyQueued(result any) bool {
	m, ok := result.(map[string]any)
	if !ok || m["isError"] == true {
		return false
	}
	value, ok := m["structuredContent"].(map[string]any)
	if !ok {
		return false
	}
	return value["deduplicated"] != true
}

// withToolWarning adds a "warning" field to a tool result built by
// toolResult/toolError (structuredContent and its text copy).
func withToolWarning(result any, warning string) any {
	m, ok := result.(map[string]any)
	if !ok || warning == "" {
		return result
	}
	value, ok := m["structuredContent"].(map[string]any)
	if !ok {
		return result
	}
	value["warning"] = warning
	return toolResult(value, m["isError"] == true)
}

func (a *App) executeCommandToolAs(ctx context.Context, caller mcpCaller, args executeCommandArgs, agentName string) (any, *rpcError) {
	if agentName == "" {
		return nil, invalidParams("agent_name is required")
	}
	// Already validated and normalized by executeCommandTool (u05, u07).
	approvalTTL, _ := parseApprovalTTL(args.ApprovalTTL)
	labels := requestLabels{Title: args.Title, Purpose: args.Purpose}
	// A name bound to an agent token can only be used with that token (N14):
	// otherwise the shared token (or no token) could queue requests in its
	// name and take its client_request_id first, so the real agent's retry
	// would be answered with someone else's request (deduplicated).
	if caller.Agent == "" && a.agentHasToken(agentName) {
		return toolError("unauthorized_bypass", fmt.Sprintf("agent_name %q has its own agent token; authenticate with that token (Authorization: Bearer <%s's agent token>), or use a different agent_name", agentName, agentName), nil), nil
	}

	// The key lock spans lookup and creation so concurrent retries with the
	// same client_request_id create one request.
	unlock := func() {}
	if args.ClientRequestID != "" {
		unlock = a.mcpRuntime.lockKey(agentName + "\x00" + args.ClientRequestID)
	}
	defer unlock()
	if existing, ok := a.existingClientRequest(agentName, args.ClientRequestID); ok {
		// AI session lines share the client_request_id namespace, but only
		// their owner's token may read them (REQ-016 §2.1, mayReadRequest).
		// execute_command never answers with one, not even to the owner: no
		// request id, no output, no session id.
		if a.isAISessionLine(existing) {
			return toolError("idempotency_conflict", "client_request_id was already used for an AI session line; use a different value", nil), nil
		}
		// A key reused for a different command or host is a mistake, not a
		// retry (u09): answering with the old request would hide that the
		// new command never ran.
		if !a.sameRequestContent(existing, args) {
			return toolError("idempotency_conflict", "client_request_id was already used for a different command or host within 24 hours; use a new value for a new command",
				map[string]any{"existing_request_id": existing.ID, "existing_connection": existing.Host, "existing_command": existing.Command}), nil
		}
		out := a.withQueuePosition(executeView(existing), existing)
		out["deduplicated"] = true
		// Same isError rule as the original answer (runBypassedCommand).
		return toolResult(out, executeFailed(existing)), nil
	}

	conn, matches, ok := a.resolveConnection(args.Host)
	if !ok {
		if len(matches) > 1 {
			return toolError("ambiguous_host", "host matches several connections; use the connection name",
				map[string]any{"candidates": matches[:min(len(matches), maxCandidates)]}), nil
		}
		return toolError("host_not_found", "host not found; use a name from list_hosts",
			map[string]any{"candidates": a.hostCandidates(args.Host, maxCandidates)}), nil
	}
	if conn.connectionType() == "Serial" {
		return toolError("serial_not_supported", "serial connections are interactive-only; not executable via MCP", nil), nil
	}

	risk := classifyRiskFor(conn, args.Command)
	if a.needsHumanApproval(conn, risk, args.Command, caller, agentName, args.ForceQueue) {
		// A connection auto-approval the human set on the approval screen
		// (u03): same connection, risk at most the approved one, never High.
		if grant, ok := a.connAutoApprovalFor(conn, risk, args.Command, args.ForceQueue); ok {
			return a.runBypassedCommand(ctx, conn, args, agentName, risk, decidedByAutoPrefix+grant.ID, unlock), nil
		}
		ttl, capped := a.effectiveApprovalTTL(approvalTTL)
		uploadCapped := false
		if adbUploadDirective(conn, args.Command) && ttl > adbFileTTL {
			// The sent bytes are kept for adbFileTTL: a longer wait would
			// end in an approval that cannot run (u05 x adb).
			ttl, uploadCapped = adbFileTTL, true
		}
		req, err := a.queueCommandWithOptions(conn, args.Command, args.Reason, labels, agentName, risk, args.ClientRequestID, args.TimeoutSeconds, args.Redact, ttl)
		if err != nil {
			return toolError("storage", err.Error(), nil), nil
		}
		out := a.withQueuePosition(executeView(req), req)
		if capped {
			out["notice"] = fmt.Sprintf("approval_ttl was capped at the maximum set by the human (%s)", ttl)
		}
		if uploadCapped {
			out["notice"] = fmt.Sprintf("approval_ttl was capped at %s: the sent content is kept only that long", adbFileTTL)
		}
		// Approval bypass needs the agent's own token; with the shared token
		// (or none) a grant for this name is ignored.
		if !args.ForceQueue && !caller.mayBypassAs(agentName) && a.agentApprovalBypassEnabled(agentName) {
			bypassNotice := "approval bypass is granted to this agent name but only works with its agent token; queued for human approval"
			if prev, ok := out["notice"].(string); ok && prev != "" {
				out["notice"] = prev + "; " + bypassNotice
			} else {
				out["notice"] = bypassNotice
			}
		}
		return toolResult(out, false), nil
	}
	return a.runBypassedCommand(ctx, conn, args, agentName, risk, "bypass:"+agentName, unlock), nil
}

// runBypassedCommand executes an approval-bypassed command. The request is
// persisted as auto_running first (a crash still leaves an audit record), and
// the agent waits at most RequestTimeout: after that it gets state=running and
// the command keeps going, detached from the HTTP request. Until then an HTTP
// disconnect cancels the command (errClientGone, recorded as interrupted).
// The run is registered with trackExec like a GUI-approved one, so
// DisconnectConnection cancels it (failed, canceled) and shutdown interrupts
// it and waits for its outcome.
//
// decidedBy is "bypass:<agent>" for an agent bypass grant or
// "auto:<grant id>" for a connection auto-approval (u03).
func (a *App) runBypassedCommand(ctx context.Context, conn Connection, args executeCommandArgs, agentName string, risk string, decidedBy string, unlockKey func()) any {
	if !a.mcpRuntime.acquireExec() {
		return busyResult()
	}
	// The run belongs to the app, not to the HTTP request, so that it can
	// outlive the request after RequestTimeout; clientGone is how an HTTP
	// disconnect cancels it while the agent still waits.
	runCtx, clientGone := context.WithCancelCause(a.appCtx)
	// Reserved before the auto_running record so a disconnect between the
	// record and the SSH start cancels it (N2); counted as running only once
	// the record exists (merge audit #2).
	reservation, ok := a.reserveExec(runCtx, conn.ID)
	execCtx := reservation.ctx
	release := func() {
		reservation.release()
		clientGone(nil)
		a.mcpRuntime.releaseExec()
	}
	if !ok {
		release()
		return busyResult()
	}
	req := newCommandRequest(conn, args.Command, args.Reason, agentName, risk, stateAutoRunning)
	req.Title, req.Purpose = args.Title, args.Purpose
	req.ExecutedCommand = args.Command
	req.ApprovedRisk = risk
	req.DecidedBy = decidedBy
	req.DecidedAt = req.RequestedAt
	req.ClientRequestID = args.ClientRequestID
	req.Redact = args.Redact
	if err := a.recordCommandRequest(req); err != nil {
		release()
		return toolError("storage", err.Error(), nil)
	}
	reservation.activate()
	// Recorded: a retry now finds it by client_request_id.
	unlockKey()

	// While the agent waits synchronously, an HTTP disconnect cancels the run.
	// The listener being stopped or restarted by ssh-gete also ends ctx (via
	// http.Server.Close), but is not a disconnect: the run is detached and
	// left to shutdown / drainMCPCommands.
	listenerStop := listenerStopping(ctx)
	stopWatch := context.AfterFunc(ctx, func() {
		if !isClosed(listenerStop) {
			clientGone(errClientGone)
		}
	})
	done := make(chan finishedRun, 1)
	go func() {
		// Released after finishRequest, so the drain sees the stored outcome.
		defer release()
		var result commandResult
		var execErr error
		if cause := stopCauseOf(execCtx); cause != nil {
			// Disconnected (or shut down, or the client left) before the
			// SSH start: record it without running the command.
			execErr = cause
		} else {
			result, execErr = a.executeSSH(withExecRequestID(execCtx, req.ID), conn, args.Command, args.TimeoutSeconds, mcpCredentialTimeout)
		}
		state := stateAutoSucceeded
		switch {
		case execErr == nil:
		case errors.Is(execErr, errClientGone):
			state = stateInterrupted
		default:
			// errShuttingDown is turned into interrupted by finishRequest;
			// errDisconnected stays auto_failed with error_kind canceled.
			state = stateAutoFailed
		}
		final, err := a.finishRequest(req, state, result, execErr)
		if final.ID == "" {
			final = req
			final.Status = state
		}
		done <- finishedRun{req: final, err: err}
	}()

	timer := time.NewTimer(a.syncResponseLimit())
	defer timer.Stop()
	select {
	case run := <-done:
		stopWatch()
		var notSaved *errFinalStateNotSaved
		if errors.As(run.err, &notSaved) {
			// The command ran but SQLite refused its outcome (audit #37).
			return toolError("storage", "the command ran but its result could not be saved: "+notSaved.err.Error(),
				map[string]any{"request_id": run.req.ID, "state": run.req.Status})
		}
		return toolResult(executeView(run.req), executeFailed(run.req))
	case <-timer.C:
		// Detach: from here on only shutdown cancels the command.
		stopWatch()
	case <-listenerStop:
		// Answer state=running before the listener closes; the run goes on.
		stopWatch()
	case <-ctx.Done():
	}
	current := req
	if latest, ok := a.findRequest(req.ID); ok {
		current = latest
	}
	out := executeView(current)
	if current.Status == stateAutoRunning {
		// §5.3 and the tool description: a detached run answers
		// state=running; get_request_status then reports auto_running until
		// it ends (N27).
		out["state"] = stateRunning
	}
	return toolResult(out, false)
}

// finishedRun is a bypassed run's recorded outcome and finishRequest's error.
type finishedRun struct {
	req CommandRequest
	err error
}

// syncResponseLimit is how long execute_command waits for a bypassed command
// before answering state=running.
func (a *App) syncResponseLimit() time.Duration {
	a.mu.RLock()
	seconds := a.mcp.RequestTimeout
	a.mu.RUnlock()
	return timeoutSeconds(seconds, 30)
}

func busyResult() any {
	return toolError("server_busy", fmt.Sprintf("too many commands running (max %d); retry later or use force_queue", maxMCPExec),
		map[string]any{"retry_after_ms": busyRetryAfter.Milliseconds()})
}

func (a *App) requestStatusTool(ctx context.Context, caller mcpCaller, args requestStatusArgs) (any, *rpcError) {
	if len(args.RequestIDs) == 0 || len(args.RequestIDs) > 20 {
		return nil, invalidParams("request_ids must contain 1-20 ids")
	}
	// Out-of-range waits are rounded into 0-mcpStatusMaxWait instead of
	// refused, and the answer says so (u02).
	applied := min(max(args.WaitSeconds, 0), mcpStatusMaxWait)
	waitInfo := map[string]any{
		"requested_seconds": args.WaitSeconds,
		"applied_seconds":   applied,
		"clamped":           applied != args.WaitSeconds,
	}
	if applied != args.WaitSeconds {
		waitInfo["message"] = fmt.Sprintf("wait_seconds was rounded to %d (allowed 0-%d; 30-45 recommended)", applied, mcpStatusMaxWait)
	}
	includeOutput := args.IncludeOutput == nil || *args.IncludeOutput
	wait := time.Duration(applied) * time.Second
	// Each ID is first resolved (u09): an exact ID, or a unique prefix of
	// one the caller may read. preset holds the answers decided here.
	//
	// An agent token may only read its own agent's requests (N12): another
	// agent's request answers not_found, exactly as an unknown ID would (so
	// it also ends a long-poll at once). The shared token and an
	// unauthenticated loopback client keep seeing every request.
	ids := make([]string, len(args.RequestIDs))
	preset := map[int]map[string]any{}
	resolvedFrom := map[int]string{}
	for i, raw := range args.RequestIDs {
		given := strings.TrimSpace(raw)
		full, view := a.resolveRequestID(caller, given)
		if view != nil {
			preset[i] = view
			continue
		}
		if caller.Agent != "" {
			if owner, ok := a.requestOwner(full); ok && owner != caller.Agent {
				preset[i] = notFoundView(given)
				continue
			}
		}
		ids[i] = full
		if full != given {
			resolvedFrom[i] = given
		}
	}
	if len(preset) > 0 {
		wait = 0
	}
	lookup := make([]string, 0, len(ids))
	for i, id := range ids {
		if preset[i] == nil {
			lookup = append(lookup, id)
		}
	}
	// A listener stop answers a long-poll with the current state instead of
	// cutting it off without a response.
	ctx, cancel := withListenerStop(ctx)
	defer cancel()
	if wait > 0 {
		if !a.mcpRuntime.acquireWaiter() {
			return busyResult(), nil
		}
		defer a.mcpRuntime.releaseWaiter()
	}
	var views []map[string]any
	if len(lookup) > 0 {
		views = a.requestStatus(ctx, caller, lookup, wait, includeOutput)
	}
	// Put the answers back in the order the agent asked.
	out := make([]map[string]any, 0, len(args.RequestIDs))
	next := 0
	for i := range args.RequestIDs {
		if view := preset[i]; view != nil {
			out = append(out, view)
			continue
		}
		view := views[next]
		next++
		if given, ok := resolvedFrom[i]; ok && view["error_kind"] != "not_found" {
			view["resolved_from"] = given
		}
		out = append(out, view)
	}
	return toolResult(statusResult(out, waitInfo), false), nil
}

// statusResult is get_request_status's answer: the entries, how long it
// actually waited, the terminal states, and whether every entry is done.
// An unknown ID counts as done: polling it again cannot change it.
func statusResult(views []map[string]any, waitInfo map[string]any) map[string]any {
	all := true
	for _, v := range views {
		if f, ok := v["finished"].(bool); ok && !f {
			all = false
		}
	}
	return map[string]any{
		"requests":     views,
		"all_finished": all,
		"final_states": finalRequestStates,
		"wait":         waitInfo,
	}
}

// requestOwner returns the agent that made request id (memory first, then
// SQLite); ok=false when the request is unknown.
func (a *App) requestOwner(id string) (string, bool) {
	if req, ok := a.findRequest(id); ok {
		return req.RequestedBy, true
	}
	if a.store == nil {
		return "", false
	}
	req, ok, err := a.store.loadCommandRequest(id)
	if err != nil || !ok {
		return "", false
	}
	return req.RequestedBy, true
}

// requestView is the agent-facing shape of a request (get_request_status and,
// without output, get_command_history).
// expiredNextAction tells the agent what to do with an expired request.
// Only commands can be resubmitted: a file transfer, an adb install / push of
// sent bytes and an AI session line answer not_resubmittable / not_found, so
// they get their own advice (final audit).
func expiredNextAction(req CommandRequest, aiLine bool) string {
	switch {
	case req.Transfer != nil:
		return "nobody approved this file transfer before expires_at; file transfers cannot be resubmitted, call put_file / get_file again"
	case aiLine || req.SessionID != "":
		return "nobody approved this AI session line before expires_at; AI session lines cannot be resubmitted, call send_line again"
	case strings.HasPrefix(req.TargetFP, "adb:") && expiredADBUpload(req.Command):
		return "nobody approved this request before expires_at; adb_install / adb_push with apk_base64 / content_base64 cannot be resubmitted, call the tool again with the content"
	}
	return "nobody approved this request before expires_at; call resubmit_request with this request_id to queue the same command again"
}

// expiredADBUpload is adbUploadDirective without the connection (the
// request's adb: fingerprint says it ran on one).
func expiredADBUpload(command string) bool {
	if !isADBDirective(command) {
		return false
	}
	op, err := parseADBDirective(command)
	return err == nil && (op.kind == "install" || op.kind == "push") && adbUploadPattern.MatchString(op.src)
}

func requestView(req CommandRequest, includeOutput bool) map[string]any {
	out := map[string]any{
		"request_id":        req.ID,
		"connection":        req.Host,
		"state":             req.Status,
		"finished":          requestIsFinal(req.Status),
		"risk":              req.Risk,
		"risk_reasons":      requestRiskReasons(req),
		"requested_command": req.Command,
		"executed_command":  req.ExecutedCommand,
		"modified_by_human": req.ExecutedCommand != "" && req.ExecutedCommand != req.Command,
		"requested_by":      req.RequestedBy,
		"requested_at":      req.RequestedAt,
		"timed_out":         req.ErrorKind == "timeout",
		"stdout_truncated":  strings.Contains(req.Stdout, outputTruncatedMarker),
		"stderr_truncated":  strings.Contains(req.Stderr, outputTruncatedMarker),
	}
	if req.ClientRequestID != "" {
		out["client_request_id"] = req.ClientRequestID
	}
	if req.Title != "" {
		out["title"] = req.Title
	}
	if req.Purpose != "" {
		out["purpose"] = req.Purpose
	}
	if req.SessionID != "" { // a line of an AI session (REQ-016)
		out["session_id"] = req.SessionID
		out["session_seq"] = req.SessionSeq
	}
	if req.DecidedBy != "" {
		out["decided_by"] = req.DecidedBy
		out["decided_at"] = req.DecidedAt
	}
	if req.ExpiresAt != "" {
		out["expires_at"] = req.ExpiresAt
	}
	if req.ResubmittedFrom != "" {
		out["resubmitted_from"] = req.ResubmittedFrom
	}
	switch req.Status {
	case statePending:
		if at := requestExpiresAt(req); !at.IsZero() {
			out["expires_in_seconds"] = max(0, int64(time.Until(at).Seconds()))
		}
	case stateExpired:
		// Say it in so many words: nobody approved it, and it can be
		// queued again as is (u05).
		out["expired"] = true
		out["next_action"] = expiredNextAction(req, false)
	}
	if req.ExitCode != nil {
		out["exit_code"] = *req.ExitCode
	}
	if req.ErrorKind != "" {
		out["error_kind"] = req.ErrorKind
	}
	if outcome, reason := requestOutcome(req); outcome != "" {
		out["outcome"] = outcome
		if reason != "" {
			out["gate_reason"] = reason
		}
	}
	if req.FinishedAt != "" {
		out["finished_at"] = req.FinishedAt
		if d, err := time.ParseDuration(req.Duration); err == nil {
			out["duration_ms"] = d.Milliseconds()
		}
	}
	if includeOutput && requestIsFinal(req.Status) {
		out["stdout"] = req.Stdout
		out["stderr"] = agentStderr(req.Stderr, req.ErrorKind)
	}
	if len(req.Redact) > 0 {
		out["redact"] = req.Redact
	}
	transferView(out, req, false)
	return out
}

// executeView is execute_command's answer: the request plus how it was
// handled and what the agent should do next.
func executeView(req CommandRequest) map[string]any {
	out := requestView(req, true)
	autoExecuted := autoDecided(req)
	out["auto_executed"] = autoExecuted
	if id, ok := strings.CutPrefix(req.DecidedBy, decidedByAutoPrefix); ok {
		out["auto_approval_id"] = id
	}
	out["requires_approval"] = !autoExecuted
	switch {
	case !requestIsFinal(req.Status):
		out["next_action"] = "call get_request_status with this request_id and wait_seconds=30-45; repeat until finished is true"
	case req.ErrorKind == "hostkey_unknown":
		out["next_action"] = "the host key is not trusted yet; ask the human to connect once from the ssh-gete GUI and verify the fingerprint"
	}
	return out
}

// executeFailed is execute_command's isError rule: an approval-bypassed run
// that the gate could not run or that did not finish (u06: outcome
// gate_failed / aborted). A command that ran and exited non-zero is not an
// error (outcome completed, exit_code). Queued requests report their outcome
// through get_request_status, so their execute_command answer is not an error.
func executeFailed(req CommandRequest) bool {
	if req.Status == stateAutoFailed {
		return !exitedNonzero(req)
	}
	return req.Status == stateInterrupted && autoDecided(req)
}

// autoDecided reports a request that ran without a human decision: an agent
// bypass grant or a connection auto-approval (u03).
func autoDecided(req CommandRequest) bool {
	return strings.HasPrefix(req.DecidedBy, "bypass:") || strings.HasPrefix(req.DecidedBy, decidedByAutoPrefix)
}

func requestIsFinal(state string) bool {
	switch state {
	case statePending, stateRunning, stateAutoRunning:
		return false
	}
	return true
}

// commandHistoryTool returns summaries (no stdout/stderr), newest first. It
// is scoped to the calling agent: the agent token's name, else agent_name.
// all_agents lifts the scope, only for Bearer-authenticated callers.
func (a *App) commandHistoryTool(caller mcpCaller, args historyArgs) (any, *rpcError) {
	if args.Limit < 0 {
		return nil, invalidParams("limit must be 1-500")
	}
	limit := args.Limit
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	limit = min(limit, maxHistoryLimit)
	args.State = strings.TrimSpace(args.State)
	if args.State != "" && !slices.Contains(requestStates, args.State) {
		return nil, invalidParams("unknown state: " + args.State)
	}
	args.ClientRequestID = strings.TrimSpace(args.ClientRequestID)
	if len(args.ClientRequestID) > maxClientRequestIDLen {
		return nil, invalidParams(fmt.Sprintf("client_request_id must be at most %d bytes", maxClientRequestIDLen))
	}
	agent, warning := resolveTokenAgentName(caller, args.AgentName)
	if warning != "" {
		result, rpcErr := a.commandHistoryToolAs(caller, args, limit, agent)
		return withToolWarning(result, warning), rpcErr
	}
	return a.commandHistoryToolAs(caller, args, limit, agent)
}

func (a *App) commandHistoryToolAs(caller mcpCaller, args historyArgs, limit int, agent string) (any, *rpcError) {
	if args.AllAgents {
		if !a.bearerAuthenticated(caller) {
			return toolError("unauthorized_bypass", "all_agents requires Bearer authentication", nil), nil
		}
		agent = ""
	} else if agent == "" {
		return nil, invalidParams("agent_name is required (or all_agents with Bearer authentication)")
	}

	// AI session lines of other agents stay hidden even with all_agents
	// (REQ-016 isolation: only the owner's token sees them).
	filter := historyFilter{HostName: strings.TrimSpace(args.Host), State: args.State, RequestedBy: agent,
		ClientRequestID: args.ClientRequestID, Limit: limit,
		HideSessionLines: true, SessionViewer: caller.Agent}
	if filter.HostName != "" {
		if conn, _, ok := a.resolveConnection(filter.HostName); ok {
			filter.ConnectionID = conn.ID
		}
	}
	requests, err := a.commandHistory(filter)
	if err != nil {
		return toolError("storage", err.Error(), nil), nil
	}
	out := make([]map[string]any, 0, len(requests))
	for _, req := range requests {
		out = append(out, requestView(req, false))
	}
	scope := agent
	if scope == "" {
		scope = "*"
	}
	return toolResult(map[string]any{"requests": out, "agent": scope}, false), nil
}

// bearerAuthenticated reports whether Bearer auth is on and the caller
// presented a valid token (shared or per-agent).
func (a *App) bearerAuthenticated(caller mcpCaller) bool {
	a.mu.RLock()
	enabled := a.mcp.BearerEnabled
	a.mu.RUnlock()
	return enabled && (caller.Shared || caller.Agent != "")
}

// hostCandidates suggests SSH connection names for an unknown host: names
// containing ref first, then the rest, at most limit. Only names are matched:
// ranking by conn.Host would let an agent recover hidden addresses prefix by
// prefix. Exact host matching stays in resolveConnection.
func (a *App) hostCandidates(ref string, limit int) []string {
	lower := strings.ToLower(strings.TrimSpace(ref))
	a.mu.RLock()
	defer a.mu.RUnlock()
	var near, rest []string
	for _, conn := range a.conns {
		if conn.connectionType() == "Serial" {
			continue
		}
		if lower != "" && strings.Contains(strings.ToLower(conn.Name), lower) {
			near = append(near, conn.Name)
		} else {
			rest = append(rest, conn.Name)
		}
	}
	names := append(near, rest...)
	if names == nil {
		names = []string{}
	}
	return names[:min(len(names), limit)]
}

func commandAgentName(args executeCommandArgs) string {
	if agentName := strings.TrimSpace(args.AgentName); agentName != "" {
		return agentName
	}
	return strings.TrimSpace(args.RequestedBy)
}

// toolError is a tool-level failure: isError with the code in both the text
// block and structuredContent.
func toolError(code string, message string, extra map[string]any) any {
	value := map[string]any{"error_kind": code, "message": message}
	for k, v := range extra {
		value[k] = v
	}
	return toolResult(value, true)
}

func mcpTools() []map[string]any {
	str := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	boolean := func(description string) map[string]any {
		return map[string]any{"type": "boolean", "description": description}
	}
	strArray := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	errorProps := map[string]any{
		"error_kind":     str("ツールエラーのコード（host_not_found / ambiguous_host / serial_not_supported / not_adb_host / adb_not_supported / server_busy / unauthorized_bypass / not_found / not_resubmittable）または実行エラーの種類"),
		"message":        str("エラーの説明"),
		"candidates":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": maxCandidates, "description": "候補の接続先名"},
		"retry_after_ms": map[string]any{"type": "integer", "description": "server_busy のとき、再試行までの目安（ミリ秒）"},
		"warning":        str("警告（止めずに続行したときの理由。例: agent_name がエージェント用トークンの名前と違ったのでトークン側の名前に置き換えた）"),
	}
	requestProps := map[string]any{
		"request_id":         str("要求 ID"),
		"connection":         str("解決済みの接続先名"),
		"state":              map[string]any{"type": "string", "enum": requestStates, "description": "状態。終端状態は " + strings.Join(finalRequestStates, " / ") + "（これ以上変わらない）。pending / running / auto_running は途中"},
		"finished":           boolean("終端状態（これ以上変わらない）なら true。true になったら待つのをやめてよい"),
		"risk":               map[string]any{"type": "string", "enum": []string{"Low", "Medium", "High"}},
		"risk_reasons":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "risk の理由（日本語）。例: 「cat は読み取り専用（許可一覧）」「シェルが解釈する記号 $ を含む」。High を避けたいときの手がかりになります"},
		"requested_command":  str("要求されたコマンド"),
		"executed_command":   str("実際に実行した（する）コマンド。承認時に人間が修正した場合は異なる"),
		"modified_by_human":  boolean("承認時に人間がコマンドを修正したか"),
		"requested_by":       str("要求元エージェント名"),
		"requested_at":       str("要求日時（RFC3339）"),
		"client_request_id":  str("冪等キー"),
		"session_id":         str("AI セッションの行なら、その session_id（AIS-…）"),
		"session_seq":        map[string]any{"type": "integer", "description": "AI セッション内の何行目か"},
		"decided_by":         str("承認・拒否した主体（gui / bypass:<agent> / auto:<自動通過ID>）"),
		"decided_at":         str("承認・拒否の日時"),
		"expires_at":         str("承認待ちの期限（RFC3339）"),
		"expires_in_seconds": map[string]any{"type": "integer", "description": "pending のとき、承認期限までの残り秒数"},
		"expired":            boolean("承認されないまま期限が切れた（state=expired）。resubmit_request で出し直せます（ファイル転送・中身を送った adb_install / adb_push・AI セッションの行は除く。next_action を見る）"),
		"resubmitted_from":   str("resubmit_request で出し直した要求なら、元の request_id"),
		"next_action":        str("次に呼ぶべき操作"),
		"exit_code":          map[string]any{"type": "integer"},
		"error_kind":         map[string]any{"type": "string", "description": "実行エラーの種類: " + strings.Join(errorKinds, " / ") + "（exit_nonzero はコマンドが非ゼロで終了しただけで、ゲートの失敗ではありません）"},
		"outcome":            map[string]any{"type": "string", "enum": requestOutcomes, "description": "結果の区分。completed = コマンドが最後まで実行された（終了コードは exit_code。非ゼロでも completed）/ gate_failed = ゲート側で実行できなかった（拒否・期限切れ・取り下げ・接続不可・認証失敗・ホスト鍵など。理由は gate_reason）/ aborted = 実行が途中で止まった（タイムアウト・中断）/ pending / running。state は互換のため従来どおり（非ゼロ終了は failed / auto_failed のまま）"},
		"gate_reason":        str("outcome が gate_failed / aborted のときの理由（rejected / expired / withdrawn / interrupted / connect / auth / hostkey / timeout など）"),
		"timed_out":          boolean("実行がタイムアウトしたか"),
		"duration_ms":        map[string]any{"type": "integer"},
		"finished_at":        str("終了日時"),
		"stdout":             str("標準出力（終了後のみ）"),
		"stderr":             str("標準エラー（終了後のみ）"),
		"stdout_truncated":   boolean("stdout が上限で切り詰められたか"),
		"stderr_truncated":   boolean("stderr が上限で切り詰められたか"),
		"title":              str("件名（execute_command の title）"),
		"purpose":            str("用途（execute_command の purpose）"),
		"queue_position":     map[string]any{"type": "integer", "description": "承認待ち（pending）のとき、承認待ち全体の中で古い順に何番目か（1 が先頭）"},
		"queue_length":       map[string]any{"type": "integer", "description": "承認待ち（pending）のとき、承認待ちの総数"},
		"message":            str("request_id が見つからないときの説明"),
		"redact":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "出力に適用した伏せ字の正規表現"},
		"transfer":           map[string]any{"type": "object", "description": "put_file / get_file の要求なら転送の内容: direction（put / get）・path・size・sha256・overwrite"},
		"content_base64":     str("get_file の結果（base64）。get_request_status で include_output のとき、終了後に返します"),
		"content_available":  boolean("get_file の内容をまだ保持しているか"),
		"hint":               str("not_found のとき、見つからない理由の候補（末尾欠けの ID・別のトークンで作った要求など）"),
		"resolved_from":      str("前方一致で引いたとき、指定された元の request_id（request_id は解決後の完全な ID）"),
		"candidate_request_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": maxCandidates,
			"description": "error_kind=ambiguous_request_id のとき、前方一致した request_id の候補"},
	}
	executeProps := map[string]any{
		"requires_approval":   boolean("人間の承認が必要か"),
		"auto_executed":       boolean("承認省略または接続先の自動通過で即時実行されたか"),
		"auto_approval_id":    str("接続先の自動通過で実行したとき、その自動通過の ID（AUTO-…）"),
		"deduplicated":        boolean("同じ client_request_id・同じ中身（接続先とコマンド）の既存要求を返したか"),
		"existing_request_id": str("error_kind=idempotency_conflict のとき、その client_request_id を先に使った要求の request_id"),
		"existing_connection": str("error_kind=idempotency_conflict のとき、先の要求の接続先"),
		"existing_command":    str("error_kind=idempotency_conflict のとき、先の要求のコマンド"),
		"next_action":         str("次に呼ぶべき操作"),
		"notice":              str("補足（承認省略が無効化された理由など）"),
	}
	for k, v := range requestProps {
		executeProps[k] = v
	}
	for k, v := range errorProps {
		executeProps[k] = v
	}
	resubmitProps := map[string]any{
		"original_state": str("元の要求の状態（expired など）"),
		"state":          map[string]any{"type": "string", "enum": requestStates, "description": "新しい要求の状態。not_resubmittable のときは元の要求の状態"},
	}
	for k, v := range executeProps {
		if _, ok := resubmitProps[k]; !ok {
			resubmitProps[k] = v
		}
	}
	object := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props}
	}
	withErrors := func(props map[string]any) map[string]any {
		merged := map[string]any{}
		for k, v := range props {
			merged[k] = v
		}
		for k, v := range errorProps {
			merged[k] = v
		}
		return object(merged)
	}

	executeSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"host":              str("接続先名（list_hosts の name）"),
			"command":           str("実行するコマンド"),
			"reason":            str("実行理由（承認者に表示されます）"),
			"agent_name":        str("要求元エージェント名。例: claude-desktop, codex-local（エージェント用トークンで認証した場合は省略可。トークンの名前と違う値を渡すとトークン側の名前に置き換えて warning を返し、その要求は承認省略せず承認キューへ入れます）"),
			"requested_by":      str("非推奨: agent_name の旧名"),
			"client_request_id": map[string]any{"type": "string", "maxLength": maxClientRequestIDLen, "description": "冪等キー。24時間以内に同じ agent_name と値で、同じ接続先・同じコマンドを再送すると新規実行せず既存の要求を deduplicated=true で返します（承認待ちの間は 24 時間を過ぎても）。接続先かコマンドが違うと idempotency_conflict（existing_request_id 付き）になります。request_id を見失ったら get_command_history の client_request_id で引けます"},
			"force_queue":       boolean("承認省略が許可されていても承認キューに入れる"),
			"redact": map[string]any{"type": "array", "maxItems": maxRedactPatterns, "items": map[string]any{"type": "string", "maxLength": maxRedactPatternLen},
				"description": "出力の伏せ字にする正規表現（RE2）。stdout と stderr の一致した所を [REDACTED] に置き換えてから保存・返却します（承認者の画面とデータベースにも伏せ字で残ります）。キャプチャグループがあれば 1 番目のグループだけを伏せます（例: \"token=(\\S+)\"）。空文字列に一致する式は使えません"},
			"timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 3600, "description": "実行タイムアウト（省略時は接続先の設定）"},
			"approval_ttl":    approvalTTLSchema(),
			"title":           map[string]any{"type": "string", "maxLength": maxTitleRunes, "description": "件名（任意・1行）。承認画面・一覧・履歴・通知の見出しに表示されます。例: P-252 DB バックアップ確認"},
			"purpose":         map[string]any{"type": "string", "maxLength": maxPurposeRunes, "description": "用途（任意）。何のための作業かを承認者に伝えます。承認画面・履歴・通知に表示されます"},
		},
		"required":             []string{"host", "command"},
		"additionalProperties": false,
	}
	hostProps := map[string]any{
		"name":                 str("接続先名"),
		"type":                 map[string]any{"type": "string", "enum": []string{"ssh", "serial", "adb"}},
		"executable":           boolean("MCP から実行できるか（serial は常に false、adb は true）"),
		"tags":                 strArray,
		"description":          str("接続先の説明"),
		"connected":            boolean("ターミナルか実行中のコマンドで接続しているか"),
		"connected_since":      str("接続開始の日時"),
		"open_terminals":       map[string]any{"type": "integer"},
		"inflight":             map[string]any{"type": "integer"},
		"pending_approvals":    map[string]any{"type": "integer"},
		"in_use":               boolean("serial: このアプリのターミナルで使用中か"),
		"cwd":                  str("ssh のみ: コマンドと AI セッションが始まる作業フォルダ（接続先に登録された値。空ならログイン時のフォルダ＝通常はホーム）"),
		"path_prepend":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "ssh のみ: PATH の先頭に自動で追加されるフォルダ"},
		"env_names":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "ssh のみ: 自動で設定される環境変数の名前（値は返しません）"},
		"ai_session_available": boolean("ssh のみ: AI セッション（open_session / send_line）をこの接続先で使えるか。false なら人が「AI セッション」→「設定」で有効にする必要があります"),
		"ai_session_shell":     boolean("ssh のみ: open_session の mode=shell をこの接続先で使えるか"),
		"device_serial":        str("adb: この接続先が結び付いている端末のシリアル（adb -s に渡す値）"),
		"transport":            str("adb: usb か tcp"),
		"adb":                  map[string]any{"type": "object", "description": "adb: ゲート PC 上の adb 実行ファイル（found / source / path）"},
	}
	return append([]map[string]any{
		{
			"name":        "list_hosts",
			"title":       "接続先一覧",
			"description": "ssh-gete に登録された接続先と、接続中・実行中・承認待ちの件数を返します。type=serial の接続先は MCP から実行できません。type=adb の接続先（ゲート PC に USB でつないだ Android 端末）は execute_command（adb shell）と adb_* ツールで操作できます（put_file / get_file・cwd・path_prepend・env_names・AI セッションは ssh のみ）。cwd・path_prepend・env_names は接続先に登録された作業フォルダと環境で、execute_command と AI セッションには自動で適用されるため、毎回 cd や export PATH=... を前に付ける必要はありません。ai_session_available が true なら、cd や環境変数を保ったまま複数行を送る AI セッション（open_session）を使えます。",
			"annotations": map[string]any{"title": "接続先一覧", "readOnlyHint": true, "idempotentHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"connected_only": boolean("接続中（serial は使用中）の接続先だけ返す"),
					"tag":            str("このタグを持つ接続先だけ返す"),
				},
				"additionalProperties": false,
			},
			"outputSchema": withErrors(map[string]any{
				"hosts": map[string]any{"type": "array", "items": object(hostProps)},
			}),
		},
		{
			"name":         "execute_command",
			"title":        "コマンド実行を要求",
			"description":  "SSH コマンド（type=adb の接続先では adb -s <シリアル> shell のコマンド）の実行を要求します。原則として人間の承認キューに入り state=pending と request_id を返します。結果は get_request_status で待って取得してください。ssh の接続先では、コマンドは接続先に登録された作業フォルダ（list_hosts の cwd）で、登録された PATH・環境変数を設定してから実行されます（cd や export を毎回前に付ける必要はありません。移動できないときは実行せず終了コード 201）。同じ接続先で何段も続ける作業は、ai_session_available が true なら open_session / send_line の方が向いています。エージェント用トークンで認証し承認省略を許可されたエージェントのコマンドは、許可されたリスク上限（既定 Medium）まで即時実行されます（High は人が GUI でリスク上限を High にした場合だけ）。人が承認画面でその接続先に「自動通過」（8時間・24時間・7日間）を設定した場合も、同じ接続先・承認したリスク以下（High は除く）のコマンドは即時実行されます（decided_by=auto:<ID>）。結果には risk と、その理由 risk_reasons が付きます。読み取り系のコマンドは、パスを単一引用符で囲む（例: cat '/var/log/my app.log'）と Low のまま判定されます。二重引用符・$・バッククォート・リダイレクトは High です。即時実行が RequestTimeout を超えると state=running を返し、実行は続きます。コマンドが実行できて非ゼロで終了した場合（grep の 1 など）はエラー扱い（isError）にせず、outcome=completed と exit_code を返します（type=adb では adb の終了コード。Android 6 以前の端末は adb shell が端末側の終了コードを返さないため、常に 0 になることがあります。出力で確かめてください）。isError になるのは、即時実行でゲート側が失敗した場合（接続不可・認証失敗・ホスト鍵・タイムアウト・中断など。outcome=gate_failed / aborted）だけです。同時実行の上限を超えると server_busy と retry_after_ms を返します。承認待ちの期限は approval_ttl（1h / 8h / 24h / 7d など。既定 24h、上限は人が設定で決める）で選べます。期限までに承認されないと state=expired になり、resubmit_request で出し直せます。title（件名）と purpose（用途）を付けると、承認画面・一覧・履歴と承認待ちの通知（OS／ブラウザ通知・Webhook）に表示され、人が何の申請かをすぐ判断できます。承認待ちのときは queue_position（承認待ちの中で何番目か）と queue_length も返します。",
			"annotations":  map[string]any{"title": "コマンド実行を要求", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true},
			"inputSchema":  executeSchema,
			"outputSchema": object(executeProps),
		},
		{
			"name":         "request_command_execution",
			"title":        "コマンド実行を要求（旧名）",
			"description":  "非推奨: execute_command の別名です。入力も出力も execute_command と同じです。",
			"annotations":  map[string]any{"title": "コマンド実行を要求（旧名）", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true},
			"inputSchema":  executeSchema,
			"outputSchema": object(executeProps),
		},
		{
			"name":        "get_request_status",
			"title":       "要求の状態を取得",
			"description": "request_id の状態と結果を返します。request_id は完全な ID のほか、一意に決まる前方一致（REQ-<13桁の時刻>- を含む）でも引けます（引けたら resolved_from に元の値が入ります。複数当たると ambiguous_request_id と candidate_request_ids）。エージェント用トークンで認証した場合、ほかのエージェント（別のトークン）の要求は not_found になります。not_found には hint が付きます。wait_seconds を指定すると、いずれかの要求が終端状態になるかその秒数が経つまで待ってから返します。wait_seconds は 30〜45 秒を推奨します（多くの MCP クライアントは約 60 秒で呼び出しを打ち切るため）。最大 45 秒で、範囲外の値は拒否せず 0〜45 に丸め、wait.clamped と wait.applied_seconds で知らせます。終わったかどうかは各要求の finished（true なら終端状態）か all_finished で判定してください。終端状態は " + strings.Join(finalRequestStates, " / ") + " です。finished が false の間は同じ呼び出しを繰り返します。承認待ちの要求には expires_at と expires_in_seconds が付きます。期限を過ぎた要求は state=expired・expired=true で返り、resubmit_request で出し直せます（ファイル転送・中身を送った adb_install / adb_push・AI セッションの行は出し直せないので、next_action に従って元のツールで送り直してください）。結果は outcome で判断してください: completed（実行済み。終了コードは exit_code で、非ゼロでも completed）/ gate_failed（拒否・期限切れ・接続不可・認証失敗など。理由は gate_reason）/ aborted（タイムアウト・中断）。state は互換のため従来の値（非ゼロ終了は failed）のままです。state=pending は人の承認待ち、running / auto_running は実行中です。pending の要求には queue_position（承認待ちの中で古い順に何番目か、1 が先頭）と queue_length を付けます。",
			"annotations": map[string]any{"title": "要求の状態を取得", "readOnlyHint": true, "idempotentHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 20, "description": "request_id（完全な ID か、一意に決まる前方一致）"},
					"wait_seconds":   map[string]any{"type": "integer", "description": "終端状態になるまで待つ最大秒数（既定 0・最大 45・推奨 30〜45）。範囲外は 0〜45 に丸めます"},
					"include_output": boolean("stdout/stderr を含める（既定 true）"),
				},
				"required":             []string{"request_ids"},
				"additionalProperties": false,
			},
			"outputSchema": withErrors(map[string]any{
				"requests":     map[string]any{"type": "array", "items": object(requestProps)},
				"all_finished": boolean("すべての要求が終端状態（または not_found）なら true"),
				"final_states": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "終端状態の一覧（これ以上変わらない state）"},
				"wait": object(map[string]any{
					"requested_seconds": map[string]any{"type": "integer", "description": "指定された wait_seconds"},
					"applied_seconds":   map[string]any{"type": "integer", "description": "実際に待った上限秒数（0〜45）"},
					"clamped":           boolean("wait_seconds を範囲内に丸めたか"),
					"message":           str("丸めたときの説明"),
				}),
			}),
		},
		{
			"name":        "resubmit_request",
			"title":       "要求を出し直す",
			"description": "承認されないまま期限が切れた要求（state=expired）を、同じ接続先・同じコマンド・同じ理由・同じ timeout_seconds で新しい要求として承認キューに入れ直します。承認省略が許可されていても必ず人の承認を待ちます。新しい request_id と、元の request_id（resubmitted_from）を返します。withdrawn / interrupted / failed / auto_failed の要求も出し直せます。rejected（人が拒否した要求）は出し直せません。理由を添えて execute_command で依頼し直してください。同じ要求を続けて出し直すと、承認待ちの出し直しがあればそれを返します（deduplicated=true）。エージェント用トークンで認証した場合、出し直せるのは自分の要求だけです。",
			"annotations": map[string]any{"title": "要求を出し直す", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": true, "openWorldHint": true},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"request_id":   str("出し直す元の request_id"),
					"approval_ttl": map[string]any{"type": "string", "description": "承認待ちの期限（1h / 8h / 24h / 7d など）。省略時は元の要求と同じ長さ。人が設定した上限を超える値は上限に切り詰めます", "examples": approvalTTLChoices},
					"reason":       str("新しい実行理由（省略時は元の理由）"),
					"agent_name":   str("呼び出し元のエージェント名（エージェント用トークンで認証した場合は省略可。トークンの名前と違う値はトークン側の名前に置き換えて warning を返します）。元の要求の要求元と同じであること"),
				},
				"required":             []string{"request_id"},
				"additionalProperties": false,
			},
			"outputSchema": object(resubmitProps),
		},
		{
			"name":        "get_command_history",
			"title":       "コマンド履歴",
			"description": "承認キューと実行履歴の要約（stdout なし）を新しい順に返します。既定では呼び出し元のエージェント（エージェント用トークンの名前、または agent_name）の分だけを返します。all_agents は Bearer 認証時のみ使えます。client_request_id を指定すると、その冪等キーで作った要求だけを返します（request_id を見失ったときに使います。24時間を過ぎた分も返します）。",
			"annotations": map[string]any{"title": "コマンド履歴", "readOnlyHint": true, "idempotentHint": true, "openWorldHint": false},
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"host":              str("接続先名で絞り込み"),
					"client_request_id": map[string]any{"type": "string", "maxLength": maxClientRequestIDLen, "description": "execute_command に付けた冪等キーで絞り込み"},
					"state":             map[string]any{"type": "string", "enum": requestStates},
					"agent_name":        str("呼び出し元のエージェント名（エージェント用トークンで認証した場合は省略可。トークンの名前と違う値はトークン側の名前に置き換えて warning を返します）"),
					"limit":             map[string]any{"type": "integer", "minimum": 1, "maximum": maxHistoryLimit, "description": "件数（既定 20）"},
					"all_agents":        boolean("すべてのエージェントの履歴を返す（Bearer 認証時のみ）"),
				},
				"additionalProperties": false,
			},
			"outputSchema": withErrors(map[string]any{
				"requests": map[string]any{"type": "array", "items": object(requestProps)},
				"agent":    str("絞り込んだエージェント名（all_agents のときは *）"),
			}),
		},
	}, append(fileTransferTools(executeProps), append(adbTools(), aiSessionTools()...)...)...)
}

// toolResult wraps a tool's output. structuredContent carries the object;
// the text block repeats it as JSON for clients without structured support.
func toolResult(value map[string]any, isError bool) any {
	payload, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		payload = []byte(fmt.Sprintf(`{"error":%q}`, err.Error()))
	}
	result := map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": string(payload)},
		},
		"structuredContent": value,
	}
	if isError {
		result["isError"] = true
	}
	return result
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("MCP-Protocol-Version", latestProtocolVersion)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// approvalTTLSchema describes approval_ttl (execute_command, resubmit_request).
func approvalTTLSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"description": "承認待ちの期限。1h / 8h / 24h / 7d のような長さ（Go の時間表記か日数 Nd、最短 5m）。省略時は 24h。人が設定した上限（既定 7d）を超える値は上限に切り詰め、notice で知らせます",
		"examples":    approvalTTLChoices,
	}
}
