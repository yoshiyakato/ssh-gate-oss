package main

import (
	"strings"
	"testing"
)

// u09: request_id prefix lookup, not_found hints, history by
// client_request_id and content-checked deduplication.

// recordFixedID records a pending request on conn with an exact ID, so tests
// can build IDs that share a prefix.
func recordFixedID(t *testing.T, app *App, conn Connection, id string, agent string) {
	t.Helper()
	req := newCommandRequest(conn, "echo "+id, "test", agent, "Low", statePending)
	req.ID = id
	if err := app.recordCommandRequest(req); err != nil {
		t.Fatal(err)
	}
}

func u09Entries(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	items, _ := out["requests"].([]any)
	entries := make([]map[string]any, 0, len(items))
	for _, item := range items {
		entries = append(entries, item.(map[string]any))
	}
	return entries
}

// TestRequestStatusResolvesUniquePrefix: a request_id with its tail cut off
// is found when the prefix is unique; the answer carries the full ID and the
// value the agent sent.
func TestRequestStatusResolvesUniquePrefix(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	first, _ := callTool(t, app, "execute_command", `{"host":"lab","command":"echo prefix","agent_name":"a"}`)
	id := first["request_id"].(string)
	prefix := id[:len(id)-5]

	got := statusOf(t, app, prefix, 0)
	if got["request_id"] != id || got["resolved_from"] != prefix || got["state"] != statePending {
		t.Fatalf("prefix not resolved: %v", got)
	}
	// The exact ID carries no resolved_from.
	if exact := statusOf(t, app, id, 0); exact["request_id"] != id || exact["resolved_from"] != nil {
		t.Fatalf("exact lookup: %v", exact)
	}
	// Surrounding spaces are ignored.
	if spaced := statusOf(t, app, "  "+id+" ", 0); spaced["request_id"] != id {
		t.Fatalf("spaced lookup: %v", spaced)
	}
}

// TestRequestStatusPrefixTooShortIsNotFound: a prefix that does not pin the
// creation millisecond is not resolved, and not_found explains why an ID may
// be missing (cut-off tail, another token, client_request_id).
func TestRequestStatusPrefixTooShortIsNotFound(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	req := queueOn(t, app, conn, "echo short", "a")
	for _, ref := range []string{"REQ-", req.ID[:minRequestIDPrefixLen-1], "XYZ-" + req.ID[4:20], "nonexistent"} {
		got := statusOf(t, app, ref, 0)
		if got["error_kind"] != "not_found" || got["request_id"] != ref {
			t.Fatalf("%q: want not_found, got %v", ref, got)
		}
		hint, _ := got["hint"].(string)
		for _, want := range []string{"前方一致", "別のトークン", "get_command_history", "client_request_id"} {
			if !strings.Contains(hint, want) {
				t.Fatalf("%q: hint lacks %q: %q", ref, want, hint)
			}
		}
	}
	// A prefix of exactly the minimum length resolves (the only request).
	if got := statusOf(t, app, req.ID[:minRequestIDPrefixLen], 0); got["request_id"] != req.ID {
		t.Fatalf("minimum prefix: %v", got)
	}
}

// TestRequestStatusAmbiguousPrefix: a prefix matching several requests is
// not guessed; it answers ambiguous_request_id with the candidates, and the
// other IDs in the same call keep their order.
func TestRequestStatusAmbiguousPrefix(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	idA := "REQ-1766800000000-7-aaaaaa111111"
	idB := "REQ-1766800000000-7-aaaaaa222222"
	recordFixedID(t, app, conn, idA, "a")
	recordFixedID(t, app, conn, idB, "a")
	other := queueOn(t, app, conn, "echo other", "a")

	out, isErr := callTool(t, app, "get_request_status",
		`{"request_ids":["REQ-1766800000000-7-aaaaaa","`+other.ID+`","REQ-1766800000000-7-aaaaaa2"]}`)
	if isErr {
		t.Fatalf("error: %v", out)
	}
	entries := u09Entries(t, out)
	if len(entries) != 3 {
		t.Fatalf("entries: %v", entries)
	}
	amb := entries[0]
	cands, _ := amb["candidate_request_ids"].([]any)
	if amb["error_kind"] != "ambiguous_request_id" || len(cands) != 2 {
		t.Fatalf("ambiguous: %v", amb)
	}
	seen := map[any]bool{cands[0]: true, cands[1]: true}
	if !seen[idA] || !seen[idB] {
		t.Fatalf("candidates: %v", cands)
	}
	if entries[1]["request_id"] != other.ID || entries[1]["state"] != statePending {
		t.Fatalf("order kept: %v", entries[1])
	}
	if entries[2]["request_id"] != idB || entries[2]["resolved_from"] != "REQ-1766800000000-7-aaaaaa2" {
		t.Fatalf("unique prefix: %v", entries[2])
	}
}

// TestRequestStatusPrefixIsLiteral: LIKE wildcards in a prefix match only
// themselves (never a request whose ID merely fits the pattern).
func TestRequestStatusPrefixIsLiteral(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	recordFixedID(t, app, conn, "REQ-1766800000001-1-bbbbbb111111", "a")
	for _, ref := range []string{"REQ-1766800000001-1-%", "REQ-1766800000001-_-bbbbbb", "REQ-1766800000001-1-BBBBBB"} {
		if got := statusOf(t, app, ref, 0); got["error_kind"] != "not_found" {
			t.Fatalf("%q matched: %v", ref, got)
		}
	}
	// The store query alone escapes them too.
	rows, err := app.store.loadRequestsByIDPrefix("REQ-1766800000001-%", "", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("store wildcard: %v %v", rows, err)
	}
	rows, err = app.store.loadRequestsByIDPrefix("REQ-1766800000001-1-b", "", 10)
	if err != nil || len(rows) != 1 || rows[0].Stdout != "" {
		t.Fatalf("store prefix: %v %v", rows, err)
	}
	if rows, err := app.store.loadRequestsByIDPrefix("REQ-1766800000001-1-b", "someone-else", 10); err != nil || len(rows) != 0 {
		t.Fatalf("store owner filter: %v %v", rows, err)
	}
}

// TestRequestStatusPrefixScopedToAgentToken: with an agent token a prefix
// only resolves to that agent's own requests. Another agent's request is
// not_found (same shape as an unknown ID), never a candidate.
func TestRequestStatusPrefixScopedToAgentToken(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	tokenA := issueAgentToken(t, app, "agent-a")
	issueAgentToken(t, app, "agent-b")
	idA := "REQ-1766800000002-1-cccccc111111"
	idB := "REQ-1766800000002-1-cccccc222222"
	recordFixedID(t, app, conn, idA, "agent-a")
	recordFixedID(t, app, conn, idB, "agent-b")

	ask := func(ref string) map[string]any {
		t.Helper()
		out, isErr := callToolAuth(t, app, tokenA, "get_request_status", `{"request_ids":["`+ref+`"]}`)
		if isErr {
			t.Fatalf("error: %v", out)
		}
		entries := u09Entries(t, out)
		if len(entries) != 1 {
			t.Fatalf("entries: %v", entries)
		}
		return entries[0]
	}
	// The shared prefix resolves to agent-a's own request only.
	if got := ask("REQ-1766800000002-1-cccccc"); got["request_id"] != idA {
		t.Fatalf("own prefix: %v", got)
	}
	// agent-b's request, by prefix or by full ID: not_found with the hint.
	for _, ref := range []string{"REQ-1766800000002-1-cccccc2", idB} {
		got := ask(ref)
		if got["error_kind"] != "not_found" || got["request_id"] != ref || got["hint"] == nil || got["state"] != nil {
			t.Fatalf("%q leaked: %v", ref, got)
		}
	}
}

// TestHistoryByClientRequestID: get_command_history finds the request made
// with a client_request_id, scoped to the caller's agent.
func TestHistoryByClientRequestID(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	k1, _ := callTool(t, app, "execute_command", `{"host":"lab","command":"echo one","agent_name":"a","client_request_id":"job-1"}`)
	callTool(t, app, "execute_command", `{"host":"lab","command":"echo two","agent_name":"a","client_request_id":"job-2"}`)
	callTool(t, app, "execute_command", `{"host":"lab","command":"echo three","agent_name":"a"}`)
	callTool(t, app, "execute_command", `{"host":"lab","command":"echo one","agent_name":"b","client_request_id":"job-1"}`)

	out, isErr := callTool(t, app, "get_command_history", `{"agent_name":"a","client_request_id":" job-1 "}`)
	if isErr {
		t.Fatalf("error: %v", out)
	}
	items, _ := out["requests"].([]any)
	if len(items) != 1 {
		t.Fatalf("want 1 request, got %v", items)
	}
	got := items[0].(map[string]any)
	if got["request_id"] != k1["request_id"] || got["client_request_id"] != "job-1" || got["requested_by"] != "a" {
		t.Fatalf("history entry: %v", got)
	}
	if out, _ := callTool(t, app, "get_command_history", `{"agent_name":"a","client_request_id":"job-none"}`); len(out["requests"].([]any)) != 0 {
		t.Fatalf("unknown key: %v", out)
	}
	if _, rpcErr := app.commandHistoryTool(mcpCaller{}, historyArgs{AgentName: "a", ClientRequestID: strings.Repeat("x", maxClientRequestIDLen+1)}); rpcErr == nil {
		t.Fatalf("over-long client_request_id accepted")
	}
	// Without a store (memory path) the filter applies the same way.
	app.mu.Lock()
	store := app.store
	app.store = nil
	app.mu.Unlock()
	defer func() {
		app.mu.Lock()
		app.store = store
		app.mu.Unlock()
	}()
	rows, err := app.commandHistory(historyFilter{RequestedBy: "a", ClientRequestID: "job-2", Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].ClientRequestID != "job-2" {
		t.Fatalf("memory history: %v %v", rows, err)
	}
}

// TestClientRequestIDDifferentContentConflicts: reusing a client_request_id
// for a different command or host is an error naming the earlier request,
// and creates nothing. The same content (also by connection ID) is
// deduplicated.
func TestClientRequestIDDifferentContentConflicts(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	addTrustedConnection(t, app, srv.Connection("lab2"))
	first, _ := callTool(t, app, "execute_command", `{"host":"lab","command":"echo same","reason":"r1","agent_name":"a","client_request_id":"k"}`)
	id := first["request_id"].(string)

	for _, args := range []string{
		`{"host":"lab","command":"echo different","agent_name":"a","client_request_id":"k"}`,
		`{"host":"lab2","command":"echo same","agent_name":"a","client_request_id":"k"}`,
	} {
		out, isErr := callTool(t, app, "execute_command", args)
		if !isErr || out["error_kind"] != "idempotency_conflict" || out["existing_request_id"] != id ||
			out["existing_command"] != "echo same" || out["existing_connection"] != "lab" || out["deduplicated"] == true {
			t.Fatalf("%s: want idempotency_conflict, got %v", args, out)
		}
	}
	// Same host (by connection ID) and command, different reason: a retry.
	again, isErr := callTool(t, app, "execute_command", `{"host":"`+conn.ID+`","command":" echo same ","reason":"r2","agent_name":"a","client_request_id":"k"}`)
	if isErr || again["deduplicated"] != true || again["request_id"] != id {
		t.Fatalf("same content: %v", again)
	}
	if n := len(app.GetInitialData().Requests); n != 1 {
		t.Fatalf("requests=%d, want 1", n)
	}
}

// TestRequestsByIDPrefixFiltersBeforeLimit: rows the caller may not read do
// not take a slot of the limit, so readable matches behind them are still
// returned (u09 review: LIMIT used to apply before the readability filter).
func TestRequestsByIDPrefixFiltersBeforeLimit(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	const n = maxCandidates + 3
	hidden := map[string]bool{}
	for i := 0; i < n; i++ {
		id := "REQ-1766800000009-1-dddddd" + strings.Repeat("0", 4) + string(rune('a'+i/26)) + string(rune('a'+i%26))
		recordFixedID(t, app, conn, id, "a")
		if i < n-2 {
			hidden[id] = true
		}
	}
	keep := func(req CommandRequest) bool { return !hidden[req.ID] }
	got := app.requestsByIDPrefix("REQ-1766800000009-1-", "", maxCandidates+1, keep)
	if len(got) != 2 {
		t.Fatalf("want the 2 readable matches, got %d: %v", len(got), got)
	}
	for _, req := range got {
		if hidden[req.ID] {
			t.Fatalf("hidden row returned: %s", req.ID)
		}
	}
	// Also when only SQLite holds them.
	app.mu.Lock()
	app.requests = nil
	app.mu.Unlock()
	if got := app.requestsByIDPrefix("REQ-1766800000009-1-", "", maxCandidates+1, keep); len(got) != 2 {
		t.Fatalf("store only: want 2, got %d", len(got))
	}
}
