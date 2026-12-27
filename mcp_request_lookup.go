package main

import (
	"slices"
	"strings"
)

// minRequestIDPrefixLen is the shortest request_id prefix get_request_status
// resolves (u09): "REQ-" plus the 13-digit millisecond time and its "-".
// A prefix therefore always pins the creation millisecond, so it can only
// match requests made in that same millisecond and cannot be used to list
// requests.
const minRequestIDPrefixLen = len("REQ-1700000000000-")

// requestNotFoundHint tells an agent why a request_id can be missing (u09:
// IDs with their tail cut off, and IDs read with another agent's token).
const requestNotFoundHint = "request_id が見つかりません。完全な ID か、一意に決まる前方一致（REQ-<13桁の時刻>- を含む）を指定してください。" +
	"エージェント用トークンで呼ぶと、別のトークン（別のエージェント名）で作った要求は見えず not_found になります。要求を作ったときと同じトークンか確かめてください。" +
	"client_request_id を付けていれば get_command_history の client_request_id でも引けます。"

// notFoundView is the get_request_status entry for an ID the caller cannot
// see. It is the same for unknown IDs and for other agents' requests, so it
// reveals nothing about which one it was.
func notFoundView(id string) map[string]any {
	return map[string]any{"request_id": id, "error_kind": "not_found", "message": "request not found", "hint": requestNotFoundHint}
}

// resolveRequestID maps a request_id given to get_request_status to a full
// ID. An ID that exists is returned as is. Otherwise an ID of at least
// minRequestIDPrefixLen bytes is taken as a prefix: one readable match
// resolves to it; several answer ambiguous_request_id (view != nil); none
// leaves the ID as is, so the lookup answers not_found. Readable means what
// get_request_status may show this caller: with an agent token only its own
// requests, and never another agent's AI session line.
func (a *App) resolveRequestID(caller mcpCaller, id string) (string, map[string]any) {
	if _, ok := a.requestOwner(id); ok {
		return id, nil
	}
	if !strings.HasPrefix(id, "REQ-") || len(id) < minRequestIDPrefixLen {
		return id, nil
	}
	readable := a.requestsByIDPrefix(id, caller.Agent, maxCandidates+1, func(req CommandRequest) bool {
		return a.mayReadRequest(caller, req)
	})
	switch len(readable) {
	case 0:
		return id, nil
	case 1:
		return readable[0].ID, nil
	}
	ids := make([]string, 0, min(len(readable), maxCandidates))
	for _, req := range readable[:min(len(readable), maxCandidates)] {
		ids = append(ids, req.ID)
	}
	return id, map[string]any{
		"request_id":            id,
		"error_kind":            "ambiguous_request_id",
		"message":               "request_id prefix matches several requests; use one of candidate_request_ids",
		"candidate_request_ids": ids,
	}
}

// prefixScanLimit bounds how many SQLite rows one prefix lookup reads
// before the keep filter. A prefix pins the creation millisecond, so real
// matches are few; the margin keeps unreadable rows (other agents' AI
// session lines) from crowding readable ones out of the limit.
const prefixScanLimit = 200

// requestsByIDPrefix returns up to limit requests (without output) whose ID
// starts with prefix and that keep accepts, newest first, from memory and
// SQLite. owner != "" keeps only that agent's requests. keep is applied
// before the limit, so filtered-out rows never take a slot.
func (a *App) requestsByIDPrefix(prefix string, owner string, limit int, keep func(CommandRequest) bool) []CommandRequest {
	seen := map[string]bool{}
	var out []CommandRequest
	add := func(req CommandRequest) {
		if seen[req.ID] || !strings.HasPrefix(req.ID, prefix) || (owner != "" && req.RequestedBy != owner) {
			return
		}
		if keep != nil && !keep(req) {
			return
		}
		seen[req.ID] = true
		req.Stdout, req.Stderr = "", ""
		out = append(out, req)
	}
	// Copy the in-memory matches first: keep may read SQLite and must not
	// run while a.mu is held.
	var inMemory []CommandRequest
	a.mu.RLock()
	for _, req := range a.requests {
		if strings.HasPrefix(req.ID, prefix) {
			inMemory = append(inMemory, req)
		}
	}
	a.mu.RUnlock()
	for _, req := range inMemory {
		add(req)
	}
	if a.store != nil {
		if rows, err := a.store.loadRequestsByIDPrefix(prefix, owner, max(limit, prefixScanLimit)); err == nil {
			for _, req := range rows {
				add(req)
			}
		}
	}
	// Newest first: IDs start with the creation time in milliseconds.
	slices.SortStableFunc(out, func(x, y CommandRequest) int {
		mx, _ := parseRequestIDMillis(x.ID)
		my, _ := parseRequestIDMillis(y.ID)
		switch {
		case mx > my:
			return -1
		case mx < my:
			return 1
		}
		return strings.Compare(x.ID, y.ID)
	})
	return out[:min(len(out), limit)]
}

// sameRequestContent reports whether an execute_command retry asks for the
// same thing as the existing request with its client_request_id (u09): the
// same command on the same connection (by name, or by any reference that
// resolves to the same connection). The reason and timeout are not compared.
func (a *App) sameRequestContent(existing CommandRequest, args executeCommandArgs) bool {
	if existing.Command != args.Command {
		return false
	}
	if existing.Host == args.Host || (existing.ConnectionID != "" && existing.ConnectionID == args.Host) {
		return true
	}
	conn, _, ok := a.resolveConnection(args.Host)
	return ok && conn.ID == existing.ConnectionID
}
