package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// u05: approval_ttl, the MaxApprovalHours cap, state=expired as an explicit
// answer, and resubmit_request.

func TestParseApprovalTTL(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
		bad  bool
	}{
		{"", 0, false},
		{"1h", time.Hour, false},
		{"8h", 8 * time.Hour, false},
		{"24h", 24 * time.Hour, false},
		{"7d", 7 * 24 * time.Hour, false},
		{" 90m ", 90 * time.Minute, false},
		{"5m", 5 * time.Minute, false},
		{"4m", 0, true},
		{"0d", 0, true},
		{"-1h", 0, true},
		{"31d", 0, true},
		{"1w", 0, true},
		{"abc", 0, true},
	} {
		got, err := parseApprovalTTL(tc.in)
		if tc.bad != (err != nil) || got != tc.want {
			t.Errorf("parseApprovalTTL(%q) = %v, %v", tc.in, got, err)
		}
	}
}

func TestMaxApprovalHoursSanitized(t *testing.T) {
	for in, want := range map[int]int{0: 168, -5: 168, 1: 1, 8: 8, 720: 720, 9999: 720} {
		s := defaultMCPSettings("")
		s.MaxApprovalHours = in
		if got := sanitizeMCPSettings(s, "", "", "").MaxApprovalHours; got != want {
			t.Errorf("MaxApprovalHours %d -> %d, want %d", in, got, want)
		}
	}
	if got := defaultMCPSettings("").MaxApprovalHours; got != defaultMaxApprovalHours {
		t.Fatalf("default = %d", got)
	}
}

func setMaxApprovalHours(t *testing.T, app *App, hours int) {
	t.Helper()
	s := app.GetMCPSettings()
	s.MaxApprovalHours = hours
	if r := app.SaveMCPSettings(s); !r.OK {
		t.Fatalf("save: %s", r.Message)
	}
	if got := app.GetMCPSettings().MaxApprovalHours; got != hours {
		t.Fatalf("MaxApprovalHours = %d, want %d", got, hours)
	}
}

func ttlOf(t *testing.T, out map[string]any) time.Duration {
	t.Helper()
	requested, err1 := time.Parse(time.RFC3339, out["requested_at"].(string))
	expires, err2 := time.Parse(time.RFC3339, out["expires_at"].(string))
	if err1 != nil || err2 != nil {
		t.Fatalf("times: %v", out)
	}
	return expires.Sub(requested)
}

func TestExecuteCommandApprovalTTL(t *testing.T) {
	app := newTestApp(t)
	for _, tc := range []struct {
		ttl  string
		want time.Duration
	}{
		{"", 24 * time.Hour},
		{"1h", time.Hour},
		{"8h", 8 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
	} {
		args := `{"host":"ローカル確認用","command":"uptime","agent_name":"a"`
		if tc.ttl != "" {
			args += `,"approval_ttl":"` + tc.ttl + `"`
		}
		out, isErr := callTool(t, app, "execute_command", args+`}`)
		if isErr || out["state"] != statePending {
			t.Fatalf("%s: %v", tc.ttl, out)
		}
		if got := ttlOf(t, out); got != tc.want {
			t.Fatalf("approval_ttl %q: ttl %s, want %s", tc.ttl, got, tc.want)
		}
		if _, noticed := out["notice"]; noticed {
			t.Fatalf("approval_ttl %q: unexpected notice %v", tc.ttl, out["notice"])
		}
		if secs, ok := out["expires_in_seconds"].(float64); !ok || secs <= 0 || time.Duration(secs)*time.Second > tc.want {
			t.Fatalf("expires_in_seconds = %v", out["expires_in_seconds"])
		}
		// The stored row keeps the chosen deadline.
		id := out["request_id"].(string)
		stored, ok, err := app.store.loadCommandRequest(id)
		if err != nil || !ok || stored.ExpiresAt != out["expires_at"] {
			t.Fatalf("stored %+v ok=%v err=%v", stored, ok, err)
		}
	}

	// A bad value is an invalid-params error, and nothing is queued.
	before := len(app.GetInitialData().Requests)
	rec := app.serveTest(t, mcpCall{body: toolCall("execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"a","approval_ttl":"forever"}`)})
	var resp struct {
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Error == nil || resp.Error.Code != -32602 {
		t.Fatalf("bad approval_ttl: %s", rec.Body.String())
	}
	if after := len(app.GetInitialData().Requests); after != before {
		t.Fatalf("bad approval_ttl queued a request")
	}
}

func TestExecuteCommandApprovalTTLCapped(t *testing.T) {
	app := newTestApp(t)
	setMaxApprovalHours(t, app, 8)
	out, isErr := callTool(t, app, "execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"a","approval_ttl":"7d"}`)
	if isErr || ttlOf(t, out) != 8*time.Hour || !strings.Contains(out["notice"].(string), "capped") {
		t.Fatalf("7d over an 8h cap: %v", out)
	}
	// The default (24h) is shortened to the cap too, without a notice: the
	// agent did not ask for more.
	out, _ = callTool(t, app, "execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"a"}`)
	if ttlOf(t, out) != 8*time.Hour || out["notice"] != nil {
		t.Fatalf("default over an 8h cap: %v", out)
	}
}

// Both notices survive when the TTL is capped and the bypass grant cannot be
// used through the shared token (review minor on u05).
func TestExecuteCommandApprovalTTLCappedKeepsBothNotices(t *testing.T) {
	app := newTestApp(t)
	setMaxApprovalHours(t, app, 8)
	app.setAgentApprovalBypass("a", true)
	out, isErr := callTool(t, app, "execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"a","approval_ttl":"7d"}`)
	notice, _ := out["notice"].(string)
	if isErr || out["state"] != statePending || !strings.Contains(notice, "capped") || !strings.Contains(notice, "agent token") {
		t.Fatalf("capped + bypass notice: %v", out)
	}
}

// expireByClock moves the app clock past every deadline.
func expireByClock(app *App, ahead time.Duration) {
	app.mu.Lock()
	app.now = func() time.Time { return time.Now().Add(ahead) }
	app.mu.Unlock()
}

// TestRequestStatusReportsExpiredAtOnce: get_request_status answers
// state=expired (with expired=true and a resubmit hint) as soon as the
// deadline passes, not only after the background sweep.
func TestRequestStatusReportsExpiredAtOnce(t *testing.T) {
	app := newTestApp(t)
	out, _ := callTool(t, app, "execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"a","approval_ttl":"1h"}`)
	id := out["request_id"].(string)
	expireByClock(app, 2*time.Hour)
	got := statusOf(t, app, id, 0)
	if got["state"] != stateExpired || got["expired"] != true || !strings.Contains(got["next_action"].(string), "resubmit_request") {
		t.Fatalf("status = %v", got)
	}
	if _, ok := got["expires_in_seconds"]; ok {
		t.Fatalf("expired request still has expires_in_seconds: %v", got)
	}
	// The history says so too.
	hist, _ := callTool(t, app, "get_command_history", `{"agent_name":"a"}`)
	rows := hist["requests"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["state"] != stateExpired {
		t.Fatalf("history = %v", hist)
	}
}

// TestRequestStatusLongPollEndsAtExpiry: a long-poll on a pending request
// returns state=expired when its deadline passes within wait_seconds.
func TestRequestStatusLongPollEndsAtExpiry(t *testing.T) {
	app := newTestApp(t)
	out, _ := callTool(t, app, "execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"a","approval_ttl":"5m"}`)
	id := out["request_id"].(string)
	// 300 ms before the deadline.
	expireByClock(app, 5*time.Minute-300*time.Millisecond)
	start := time.Now()
	got := statusOf(t, app, id, 10)
	if got["state"] != stateExpired {
		t.Fatalf("status = %v", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("long-poll did not end at the deadline (%s)", elapsed)
	}
}

func TestResubmitRequest(t *testing.T) {
	app := newTestApp(t)
	out, _ := callTool(t, app, "execute_command",
		`{"host":"ローカル確認用","command":"df -h","reason":"disk check","agent_name":"a","timeout_seconds":42,"approval_ttl":"1h","client_request_id":"k1"}`)
	origID := out["request_id"].(string)

	// Still pending: not resubmittable.
	res, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+origID+`","agent_name":"a"}`)
	if !isErr || res["error_kind"] != "not_resubmittable" || res["state"] != statePending {
		t.Fatalf("pending resubmit: %v", res)
	}

	expireByClock(app, 2*time.Hour)
	res, isErr = callTool(t, app, "resubmit_request", `{"request_id":"`+origID+`","agent_name":"a","approval_ttl":"8h"}`)
	if isErr || res["state"] != statePending || res["resubmitted_from"] != origID || res["original_state"] != stateExpired {
		t.Fatalf("resubmit: %v", res)
	}
	newID := res["request_id"].(string)
	if newID == origID || res["requested_command"] != "df -h" || res["requires_approval"] != true {
		t.Fatalf("resubmit: %v", res)
	}
	if ttlOf(t, res) != 8*time.Hour {
		t.Fatalf("resubmit ttl: %v", res)
	}
	req, ok := app.findRequest(newID)
	if !ok || req.Reason != "disk check" || req.TimeoutSeconds != 42 || req.ResubmittedFrom != origID || req.ClientRequestID != "" {
		t.Fatalf("new request: %+v", req)
	}
	// Persisted with the link.
	stored, ok, err := app.store.loadCommandRequest(newID)
	if err != nil || !ok || stored.ResubmittedFrom != origID {
		t.Fatalf("stored: %+v ok=%v err=%v", stored, ok, err)
	}
	// get_request_status shows the link.
	if got := statusOf(t, app, newID, 0); got["resubmitted_from"] != origID {
		t.Fatalf("status: %v", got)
	}

	// A retry returns the same pending resubmission.
	again, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+origID+`","agent_name":"a"}`)
	if isErr || again["request_id"] != newID || again["deduplicated"] != true {
		t.Fatalf("retry: %v", again)
	}
	pending := 0
	for _, r := range app.GetInitialData().Requests {
		if r.Status == statePending {
			pending++
		}
	}
	if pending != 1 {
		t.Fatalf("pending = %d, want 1", pending)
	}

	// Without approval_ttl the original's length (8h here) is reused.
	expireByClock(app, 9*time.Hour)
	res, isErr = callTool(t, app, "resubmit_request", `{"request_id":"`+newID+`","agent_name":"a"}`)
	if isErr || res["resubmitted_from"] != newID || ttlOf(t, res) != 8*time.Hour {
		t.Fatalf("resubmit of the 8h resubmission: %v", res)
	}
}

func TestResubmitRequestRefusals(t *testing.T) {
	app := newTestApp(t)
	queue := func(agent string) string {
		out, isErr := callTool(t, app, "execute_command", `{"host":"ローカル確認用","command":"uptime","agent_name":"`+agent+`","approval_ttl":"1h"}`)
		if isErr {
			t.Fatalf("queue: %v", out)
		}
		return out["request_id"].(string)
	}
	rejected := queue("a")
	if r := app.RejectCommand(rejected); !r.OK {
		t.Fatalf("reject: %+v", r)
	}
	res, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+rejected+`","agent_name":"a"}`)
	if !isErr || res["error_kind"] != "not_resubmittable" || res["state"] != stateRejected {
		t.Fatalf("rejected: %v", res)
	}

	res, isErr = callTool(t, app, "resubmit_request", `{"request_id":"REQ-1-1-000000000000","agent_name":"a"}`)
	if !isErr || res["error_kind"] != "not_found" {
		t.Fatalf("unknown: %v", res)
	}

	// Someone else's request looks unknown.
	other := queue("b")
	expireByClock(app, 2*time.Hour)
	res, isErr = callTool(t, app, "resubmit_request", `{"request_id":"`+other+`","agent_name":"a"}`)
	if !isErr || res["error_kind"] != "not_found" {
		t.Fatalf("other agent's request: %v", res)
	}

	// With an agent token, only its own requests; and the shared/no token
	// cannot act for an agent that has a token.
	token := issueAgentToken(t, app, "c")
	enableBearer(t, app)
	res, isErr = callToolAuth(t, app, token, "resubmit_request", `{"request_id":"`+other+`"}`)
	if !isErr || res["error_kind"] != "not_found" {
		t.Fatalf("token for c on b's request: %v", res)
	}
	expireByClock(app, 0)
	own, isErr := callToolAuth(t, app, token, "execute_command", `{"host":"ローカル確認用","command":"uptime","approval_ttl":"1h"}`)
	if isErr {
		t.Fatalf("queue c: %v", own)
	}
	expireByClock(app, 2*time.Hour)
	ownID := own["request_id"].(string)
	res, isErr = callToolAuth(t, app, token, "resubmit_request", `{"request_id":"`+ownID+`"}`)
	if isErr || res["resubmitted_from"] != ownID || res["requested_by"] != "c" {
		t.Fatalf("own resubmit: %v", res)
	}
}

func TestResubmitRequestConnectionGone(t *testing.T) {
	app := newTestApp(t)
	conn := addTestConnection(t, app, Connection{Name: "gone", Host: "192.0.2.1", Port: 22, User: "u", AuthMethod: "鍵"})
	out, isErr := callTool(t, app, "execute_command", `{"host":"gone","command":"uptime","agent_name":"a","approval_ttl":"1h"}`)
	if isErr {
		t.Fatalf("queue: %v", out)
	}
	id := out["request_id"].(string)
	expireByClock(app, 2*time.Hour)
	statusOf(t, app, id, 0) // expires it
	if r := app.DeleteConnection(conn.ID); !r.OK {
		t.Fatalf("delete: %+v", r)
	}
	res, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+id+`","agent_name":"a"}`)
	if !isErr || res["error_kind"] != "host_not_found" {
		t.Fatalf("resubmit after delete: %v", res)
	}
}

// TestClientRequestIDKeptWhilePending: a request with an approval_ttl past
// the 24-hour dedup window keeps its client_request_id while it waits.
func TestClientRequestIDKeptWhilePending(t *testing.T) {
	store := newTestStore(t)
	now := time.Now()
	old := testRequest("1", "codex", "cr-7d", now.Add(-48*time.Hour))
	old.ExpiresAt = now.Add(5 * 24 * time.Hour).Format(time.RFC3339)
	lapsed := testRequest("2", "codex", "cr-lapsed", now.Add(-48*time.Hour))
	lapsed.ExpiresAt = now.Add(-time.Hour).Format(time.RFC3339)
	for _, req := range []CommandRequest{old, lapsed} {
		if err := store.insertCommandRequest(req); err != nil {
			t.Fatal(err)
		}
	}
	if found, ok, err := store.loadRequestByClientID("codex", "cr-7d", now); err != nil || !ok || found.ID != old.ID {
		t.Fatalf("pending 7d request not matched: %+v ok=%v err=%v", found, ok, err)
	}
	if _, ok, _ := store.loadRequestByClientID("codex", "cr-lapsed", now); ok {
		t.Fatalf("a lapsed request older than 24h matched")
	}
}

func TestMCPToolsListHasResubmit(t *testing.T) {
	var resubmit, execute map[string]any
	for _, tool := range mcpTools() {
		switch tool["name"] {
		case "resubmit_request":
			resubmit = tool
		case "execute_command":
			execute = tool
		}
	}
	if resubmit == nil {
		t.Fatal("resubmit_request missing")
	}
	props := resubmit["inputSchema"].(map[string]any)["properties"].(map[string]any)
	for _, k := range []string{"request_id", "approval_ttl", "reason", "agent_name"} {
		if _, ok := props[k]; !ok {
			t.Fatalf("resubmit_request input %s missing", k)
		}
	}
	if _, ok := execute["inputSchema"].(map[string]any)["properties"].(map[string]any)["approval_ttl"]; !ok {
		t.Fatal("execute_command approval_ttl missing")
	}
	if !strings.Contains(execute["description"].(string), "approval_ttl") || !strings.Contains(resubmit["description"].(string), "expired") {
		t.Fatal("descriptions do not mention the new behaviour")
	}
}

func TestConfigMaxApprovalHours(t *testing.T) {
	msg := loadConfigErr(t, "version: 1\nmcp: {maxApprovalHours: 0}\n")
	if !strings.Contains(msg, "maxApprovalHours") {
		t.Fatalf("error %q", msg)
	}
	msg = loadConfigErr(t, "version: 1\nmcp: {maxApprovalHours: 721}\n")
	if !strings.Contains(msg, "maxApprovalHours") {
		t.Fatalf("error %q", msg)
	}
	app := newConfigTestApp(t)
	t.Setenv("SSH_GETE_MCP_ADDR", "")
	if _, err := applyConfig(app, mustLoadConfig(t, "version: 1\nmcp: {maxApprovalHours: 12}\n"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := app.GetMCPSettings().MaxApprovalHours; got != 12 {
		t.Fatalf("MaxApprovalHours = %d", got)
	}
}
