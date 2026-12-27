package main

import (
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"
)

// TestRequestOutcomeTable: every state / error_kind maps to the u06 outcome.
func TestRequestOutcomeTable(t *testing.T) {
	one, zero := 1, 0
	cases := []struct {
		req           CommandRequest
		outcome, gate string
	}{
		{CommandRequest{Status: statePending}, outcomePending, ""},
		{CommandRequest{Status: stateRunning}, outcomeRunning, ""},
		{CommandRequest{Status: stateAutoRunning}, outcomeRunning, ""},
		{CommandRequest{Status: stateSucceeded, ExitCode: &zero}, outcomeCompleted, ""},
		{CommandRequest{Status: stateAutoSucceeded, ExitCode: &zero}, outcomeCompleted, ""},
		{CommandRequest{Status: stateFailed, ExitCode: &one, ErrorKind: "exit_nonzero"}, outcomeCompleted, ""},
		{CommandRequest{Status: stateAutoFailed, ExitCode: &one, ErrorKind: "exit_nonzero"}, outcomeCompleted, ""},
		{CommandRequest{Status: stateRejected}, outcomeGateFailed, stateRejected},
		{CommandRequest{Status: stateExpired}, outcomeGateFailed, stateExpired},
		{CommandRequest{Status: stateWithdrawn}, outcomeGateFailed, stateWithdrawn},
		{CommandRequest{Status: stateFailed, ErrorKind: "connect"}, outcomeGateFailed, "connect"},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: "auth"}, outcomeGateFailed, "auth"},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: "credential_unavailable"}, outcomeGateFailed, "credential_unavailable"},
		{CommandRequest{Status: stateFailed, ErrorKind: "hostkey"}, outcomeGateFailed, "hostkey"},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: "hostkey_unknown"}, outcomeGateFailed, "hostkey_unknown"},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: aiErrorKindCwdGone}, outcomeGateFailed, aiErrorKindCwdGone},
		{CommandRequest{Status: stateFailed, ErrorKind: "timeout"}, outcomeAborted, "timeout"},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: "canceled"}, outcomeAborted, "canceled"},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: aiErrorKindIncomplete}, outcomeAborted, aiErrorKindIncomplete},
		{CommandRequest{Status: stateInterrupted}, outcomeAborted, stateInterrupted},
	}
	for _, c := range cases {
		outcome, gate := requestOutcome(c.req)
		if outcome != c.outcome || gate != c.gate {
			t.Errorf("%s/%s: got %s/%s, want %s/%s", c.req.Status, c.req.ErrorKind, outcome, gate, c.outcome, c.gate)
		}
		if !slices.Contains(requestOutcomes, outcome) {
			t.Errorf("%s: outcome %q not in the schema enum", c.req.Status, outcome)
		}
	}
	// Every state the agent can see has an outcome.
	for _, state := range requestStates {
		if outcome, _ := requestOutcome(CommandRequest{Status: state}); outcome == "" {
			t.Errorf("state %s has no outcome", state)
		}
	}
}

// TestExecuteFailedRule: only gate failures and aborted runs of bypassed
// commands are isError; a non-zero exit is not (u06).
func TestExecuteFailedRule(t *testing.T) {
	one := 1
	bypass := "bypass:trusted"
	cases := []struct {
		req  CommandRequest
		want bool
	}{
		{CommandRequest{Status: stateAutoFailed, ExitCode: &one, ErrorKind: "exit_nonzero", DecidedBy: bypass}, false},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: "connect", DecidedBy: bypass}, true},
		{CommandRequest{Status: stateAutoFailed, ErrorKind: "timeout", DecidedBy: bypass}, true},
		{CommandRequest{Status: stateInterrupted, DecidedBy: bypass}, true},
		{CommandRequest{Status: stateInterrupted, DecidedBy: decidedByGUI}, false},
		{CommandRequest{Status: stateFailed, ErrorKind: "connect", DecidedBy: decidedByGUI}, false},
		{CommandRequest{Status: stateAutoSucceeded, DecidedBy: bypass}, false},
	}
	for _, c := range cases {
		if got := executeFailed(c.req); got != c.want {
			t.Errorf("%s/%s/%s: executeFailed=%v, want %v", c.req.Status, c.req.ErrorKind, c.req.DecidedBy, got, c.want)
		}
	}
	if !sendLineFailed(mcpAISessionSendView{State: stateAutoFailed, Outcome: outcomeGateFailed}) ||
		sendLineFailed(mcpAISessionSendView{State: stateAutoFailed, Outcome: outcomeCompleted}) ||
		!sendLineFailed(mcpAISessionSendView{State: stateInterrupted}) ||
		sendLineFailed(mcpAISessionSendView{State: statePending}) {
		t.Fatal("sendLineFailed rule")
	}
}

// TestExitNonzeroOverMCP: through the real MCP tools, a bypassed command that
// exits non-zero answers isError=false with outcome completed and exit_code,
// and get_request_status / get_command_history carry the same outcome. The
// legacy state / error_kind fields are kept.
func TestExitNonzeroOverMCP(t *testing.T) {
	app := newTestApp(t)
	_, token := bypassAgent(t, app)
	out, isErr := callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"exit 2","agent_name":"trusted"}`)
	if isErr || out["state"] != stateAutoFailed || out["error_kind"] != "exit_nonzero" ||
		out["exit_code"] != float64(2) || out["outcome"] != outcomeCompleted || out["gate_reason"] != nil {
		t.Fatalf("exit 2: isError=%v %v", isErr, out)
	}
	id := out["request_id"].(string)
	status, isErr := callToolAuth(t, app, token, "get_request_status", `{"request_ids":["`+id+`"]}`)
	reqs := status["requests"].([]any)
	got := reqs[0].(map[string]any)
	if isErr || got["outcome"] != outcomeCompleted || got["exit_code"] != float64(2) || got["state"] != stateAutoFailed {
		t.Fatalf("status: %v", status)
	}
	history, _ := callToolAuth(t, app, token, "get_command_history", `{}`)
	if h := history["requests"].([]any)[0].(map[string]any); h["outcome"] != outcomeCompleted {
		t.Fatalf("history: %v", history)
	}
	ok, isErr := callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"echo fine","agent_name":"trusted"}`)
	if isErr || ok["outcome"] != outcomeCompleted || ok["exit_code"] != float64(0) {
		t.Fatalf("echo: isError=%v %v", isErr, ok)
	}
}

// TestQueuedOutcomes: queued requests report gate_failed for a rejection and
// completed for an approved command that exited non-zero.
func TestQueuedOutcomes(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))

	rejected := queueOn(t, app, conn, "echo a", "agent")
	if !app.RejectCommand(rejected.ID).OK {
		t.Fatal("reject failed")
	}
	approved := queueOn(t, app, conn, "exit 1", "agent")
	app.ApproveCommand(approved.ID, "")
	status, isErr := callTool(t, app, "get_request_status", `{"request_ids":["`+rejected.ID+`","`+approved.ID+`"]}`)
	reqs := status["requests"].([]any)
	rej, ran := reqs[0].(map[string]any), reqs[1].(map[string]any)
	if isErr || rej["outcome"] != outcomeGateFailed || rej["gate_reason"] != stateRejected || rej["state"] != stateRejected {
		t.Fatalf("rejected: %v", rej)
	}
	if ran["outcome"] != outcomeCompleted || ran["state"] != stateFailed || ran["exit_code"] != float64(1) || ran["error_kind"] != "exit_nonzero" {
		t.Fatalf("approved exit 1: %v", ran)
	}
}

// TestOutcomeInToolSchemas: the schemas and descriptions tell agents about
// outcome (u06).
func TestOutcomeInToolSchemas(t *testing.T) {
	found := map[string]bool{}
	for _, tool := range mcpTools() {
		name := tool["name"].(string)
		b, _ := json.Marshal(tool)
		raw := string(b)
		switch name {
		case "execute_command", "get_request_status", "send_line":
			if !strings.Contains(raw, `"outcome"`) || !strings.Contains(raw, "completed") || !strings.Contains(raw, "gate_failed") {
				t.Errorf("%s: outcome missing from schema", name)
			}
			if !strings.Contains(tool["description"].(string), "outcome") {
				t.Errorf("%s: description does not mention outcome", name)
			}
			found[name] = true
		}
	}
	if len(found) != 3 {
		t.Fatalf("tools found: %v", found)
	}
}

// closedTCPPort returns a loopback port nothing listens on.
func closedTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}
