package main

import (
	"strings"
	"testing"
)

// u08: resolveTokenAgentName — the agent token's name wins over agent_name.
func TestResolveTokenAgentName(t *testing.T) {
	cases := []struct {
		caller   mcpCaller
		declared string
		want     string
		warn     bool
	}{
		{mcpCaller{Agent: "alice"}, "", "alice", false},
		{mcpCaller{Agent: "alice"}, "alice", "alice", false},
		{mcpCaller{Agent: "alice"}, " alice ", "alice", false},
		{mcpCaller{Agent: "alice"}, "claude-code", "alice", true},
		{mcpCaller{Shared: true}, "bob", "bob", false},
		{mcpCaller{}, "bob", "bob", false},
		{mcpCaller{}, "", "", false},
	}
	for _, c := range cases {
		got, warning := resolveTokenAgentName(c.caller, c.declared)
		if got != c.want || (warning != "") != c.warn {
			t.Fatalf("%+v %q: got %q warning %q", c.caller, c.declared, got, warning)
		}
		if c.warn && (!strings.Contains(warning, `"`+c.caller.Agent+`"`) || !strings.Contains(warning, `"`+c.declared+`"`)) {
			t.Fatalf("warning must name both the declared and the token's name: %q", warning)
		}
	}
}

// u08 (MCP level): an agent token with a different agent_name is not refused.
// The request is recorded under the token's name, a warning names the right
// name, and the mismatch is never approval-bypassed.
func TestAgentTokenMismatchedNameIsOverwrittenWithWarning(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	token := issueAgentToken(t, app, "trusted")
	app.setAgentApprovalBypass("trusted", true)

	for _, tool := range []string{"execute_command", "request_command_execution"} {
		out, isErr := callToolAuth(t, app, token, tool, `{"host":"lab","command":"echo hi","agent_name":"claude-code"}`)
		if isErr || out["error_kind"] != nil {
			t.Fatalf("%s: mismatch must not stop the request: %v", tool, out)
		}
		if out["requested_by"] != "trusted" {
			t.Fatalf("%s: requested_by=%v, want the token's name", tool, out["requested_by"])
		}
		w, _ := out["warning"].(string)
		if !strings.Contains(w, `"trusted"`) || !strings.Contains(w, `"claude-code"`) {
			t.Fatalf("%s: warning=%q", tool, w)
		}
		if out["state"] != statePending || out["auto_executed"] == true {
			t.Fatalf("%s: a mismatched name must be queued, not bypassed: %v", tool, out)
		}
		if !strings.Contains(w, "queued for human approval") {
			t.Fatalf("%s: a newly queued request should say so: %q", tool, w)
		}
	}
	if execs := srv.Execs(); len(execs) != 0 {
		t.Fatalf("mismatched request ran without approval: %v", execs)
	}

	// Errors after the override still carry the warning.
	out, isErr := callToolAuth(t, app, token, "execute_command", `{"host":"nowhere","command":"echo hi","agent_name":"claude-code"}`)
	if !isErr || out["error_kind"] != "host_not_found" || out["warning"] == nil {
		t.Fatalf("host_not_found with mismatch: %v", out)
	}
	if w, _ := out["warning"].(string); strings.Contains(w, "queued") {
		t.Fatalf("an error must not claim the request was queued: %q", w)
	}

	// A deduplicated answer (earlier request, run without approval) must not
	// claim it was queued because of the mismatch.
	out, _ = callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"echo dup","agent_name":"trusted","client_request_id":"dup-1"}`)
	if out["auto_executed"] != true {
		t.Fatalf("matching name with id: %v", out)
	}
	out, _ = callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"echo dup","agent_name":"claude-code","client_request_id":"dup-1"}`)
	if out["deduplicated"] != true || out["warning"] == nil {
		t.Fatalf("dedup with mismatch: %v", out)
	}
	if w, _ := out["warning"].(string); strings.Contains(w, "queued") {
		t.Fatalf("a deduplicated answer must not claim it was queued: %q", w)
	}

	// A matching (or omitted) name has no warning and still bypasses.
	out, _ = callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"echo own","agent_name":"trusted"}`)
	if out["warning"] != nil || out["auto_executed"] != true {
		t.Fatalf("matching name: %v", out)
	}

	// get_command_history: overwritten to the token's scope, with a warning.
	out, isErr = callToolAuth(t, app, token, "get_command_history", `{"agent_name":"someone-else"}`)
	if isErr || out["agent"] != "trusted" {
		t.Fatalf("history mismatch: %v", out)
	}
	if w, _ := out["warning"].(string); !strings.Contains(w, `"trusted"`) {
		t.Fatalf("history warning=%q", w)
	}
	reqs, _ := out["requests"].([]any)
	if len(reqs) != 4 {
		t.Fatalf("history should list the token's 4 requests: %v", out)
	}
	out, _ = callToolAuth(t, app, token, "get_command_history", `{}`)
	if out["warning"] != nil || out["agent"] != "trusted" {
		t.Fatalf("history without name: %v", out)
	}
}

// u08: the shared (admin) token keeps the old behaviour — a token-bound name
// is refused — and the message names the agent_name involved.
func TestSharedTokenTokenBoundNameErrorNamesAgent(t *testing.T) {
	app := newTestApp(t)
	shared := enableBearer(t, app)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	issueAgentToken(t, app, "trusted")

	out, isErr := callToolAuth(t, app, shared, "execute_command", `{"host":"lab","command":"echo hi","agent_name":"trusted"}`)
	if !isErr || out["error_kind"] != "unauthorized_bypass" {
		t.Fatalf("shared token: %v", out)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, `"trusted"`) {
		t.Fatalf("message should name the agent: %q", msg)
	}
	if out["warning"] != nil {
		t.Fatalf("shared token gets no override warning: %v", out)
	}
	// The shared token's history keeps the declared name (no override).
	out, isErr = callToolAuth(t, app, shared, "get_command_history", `{"agent_name":"whoever"}`)
	if isErr || out["agent"] != "whoever" || out["warning"] != nil {
		t.Fatalf("shared history: %v", out)
	}
}
