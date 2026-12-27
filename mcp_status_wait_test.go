package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// u02: get_request_status rounds wait_seconds into 0-45 instead of refusing
// it, reports the rounding, and marks each entry finished:true/false.

// statusCall runs get_request_status and returns the whole structured answer.
func statusCall(t *testing.T, app *App, args string) map[string]any {
	t.Helper()
	out, isErr := callTool(t, app, "get_request_status", args)
	if isErr {
		t.Fatalf("get_request_status error: %v", out)
	}
	return out
}

func TestFinalRequestStatesMatchRequestIsFinal(t *testing.T) {
	for _, state := range requestStates {
		if got, want := slices.Contains(finalRequestStates, state), requestIsFinal(state); got != want {
			t.Fatalf("state %s: in finalRequestStates=%v, requestIsFinal=%v", state, got, want)
		}
	}
	for _, state := range finalRequestStates {
		if !slices.Contains(requestStates, state) {
			t.Fatalf("final state %s is not a request state", state)
		}
	}
}

// TestRequestStatusWaitAboveMaxIsClamped: wait_seconds=600 is accepted,
// applied as 45, and the long-poll still wakes on approval.
func TestRequestStatusWaitAboveMaxIsClamped(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	req := queueOn(t, app, conn, "echo clamped", "agent")
	go func() {
		time.Sleep(200 * time.Millisecond)
		app.ApproveCommand(req.ID, "")
	}()
	start := time.Now()
	out := statusCall(t, app, `{"request_ids":["`+req.ID+`"],"wait_seconds":600}`)
	if elapsed := time.Since(start); elapsed >= 10*time.Second {
		t.Fatalf("long-poll did not wake on change (took %s)", elapsed)
	}
	wait, _ := out["wait"].(map[string]any)
	if wait["requested_seconds"] != float64(600) || wait["applied_seconds"] != float64(mcpStatusMaxWait) || wait["clamped"] != true {
		t.Fatalf("wait info: %v", wait)
	}
	if msg, _ := wait["message"].(string); !strings.Contains(msg, "45") {
		t.Fatalf("clamp message: %q", msg)
	}
	entry := out["requests"].([]any)[0].(map[string]any)
	if entry["state"] != stateSucceeded || entry["finished"] != true || out["all_finished"] != true {
		t.Fatalf("finished not reported: %v", out)
	}
}

// TestRequestStatusWaitIsReallyCapped: with nothing changing, the
// long-poll returns after the cap, not after the requested wait_seconds.
// The cap is shortened to 1 s so the test stays fast.
func TestRequestStatusWaitIsReallyCapped(t *testing.T) {
	saved := mcpStatusMaxWait
	mcpStatusMaxWait = 1
	t.Cleanup(func() { mcpStatusMaxWait = saved })
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	req := queueOn(t, app, conn, "echo capped", "agent")
	start := time.Now()
	out := statusCall(t, app, `{"request_ids":["`+req.ID+`"],"wait_seconds":600}`)
	elapsed := time.Since(start)
	if elapsed < 900*time.Millisecond || elapsed > 10*time.Second {
		t.Fatalf("long-poll took %s, want about the 1 s cap", elapsed)
	}
	wait := out["wait"].(map[string]any)
	if wait["applied_seconds"] != float64(1) || wait["clamped"] != true {
		t.Fatalf("wait info: %v", wait)
	}
	entry := out["requests"].([]any)[0].(map[string]any)
	if entry["state"] != statePending || entry["finished"] != false || out["all_finished"] != false {
		t.Fatalf("pending must stay finished:false: %v", out)
	}
}

// TestRequestStatusWait60NoLongerRejected: the old maximum 60 is rounded,
// not refused (it used to be accepted; now it must not raise an error).
func TestRequestStatusWait60NoLongerRejected(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	req := queueOn(t, app, conn, "echo sixty", "agent")
	app.ApproveCommand(req.ID, "")
	out := statusCall(t, app, `{"request_ids":["`+req.ID+`"],"wait_seconds":60}`)
	wait := out["wait"].(map[string]any)
	if wait["applied_seconds"] != float64(45) || wait["clamped"] != true {
		t.Fatalf("wait info: %v", wait)
	}
}

// TestRequestStatusNegativeWaitIsZero: a negative wait is rounded to 0 and
// returns at once with finished:false for a pending request.
func TestRequestStatusNegativeWaitIsZero(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	req := queueOn(t, app, conn, "echo never", "agent")
	start := time.Now()
	out := statusCall(t, app, `{"request_ids":["`+req.ID+`"],"wait_seconds":-5}`)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("negative wait waited %s", elapsed)
	}
	wait := out["wait"].(map[string]any)
	if wait["applied_seconds"] != float64(0) || wait["clamped"] != true || wait["requested_seconds"] != float64(-5) {
		t.Fatalf("wait info: %v", wait)
	}
	entry := out["requests"].([]any)[0].(map[string]any)
	if entry["state"] != statePending || entry["finished"] != false || out["all_finished"] != false {
		t.Fatalf("pending must be finished:false: %v", out)
	}
	if n := len(srv.Execs()); n != 0 {
		t.Fatalf("pending request executed: %d", n)
	}
}

// TestRequestStatusInRangeWaitNotClamped: an in-range wait is applied as
// given, without a message, and the answer lists the terminal states.
func TestRequestStatusInRangeWaitNotClamped(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := addTrustedConnection(t, app, srv.Connection("lab"))
	req := queueOn(t, app, conn, "echo one", "agent")
	out := statusCall(t, app, `{"request_ids":["`+req.ID+`"],"wait_seconds":1}`)
	wait := out["wait"].(map[string]any)
	if wait["applied_seconds"] != float64(1) || wait["clamped"] != false {
		t.Fatalf("wait info: %v", wait)
	}
	if _, ok := wait["message"]; ok {
		t.Fatalf("unexpected message: %v", wait)
	}
	states, _ := out["final_states"].([]any)
	if len(states) != len(finalRequestStates) {
		t.Fatalf("final_states: %v", out["final_states"])
	}
	for i, s := range states {
		if s != finalRequestStates[i] {
			t.Fatalf("final_states: %v", states)
		}
	}
}

// TestRequestStatusUnknownIDIsFinished: an unknown ID ends polling.
func TestRequestStatusUnknownIDIsFinished(t *testing.T) {
	app := newTestApp(t)
	out := statusCall(t, app, `{"request_ids":["REQ-nope"],"wait_seconds":30}`)
	if out["all_finished"] != true {
		t.Fatalf("unknown id must end polling: %v", out)
	}
}

// TestExecuteViewCarriesFinished: execute_command's answer also says whether
// the request is done, and its next_action recommends 30-45 seconds.
func TestExecuteViewCarriesFinished(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	queued, isErr := callTool(t, app, "execute_command", `{"host":"lab","command":"echo q","agent_name":"agent"}`)
	if isErr || queued["finished"] != false {
		t.Fatalf("queued request: %v", queued)
	}
	if next, _ := queued["next_action"].(string); !strings.Contains(next, "30-45") || !strings.Contains(next, "finished") {
		t.Fatalf("next_action: %q", next)
	}
}

// TestRequestStatusToolSchemaU02: the tool description recommends 30-45 s,
// the input schema no longer caps wait_seconds (so clients do not refuse
// 60 before the server can round it), and the outputs declare finished.
func TestRequestStatusToolSchemaU02(t *testing.T) {
	app := newTestApp(t)
	rec := app.serveTest(t, mcpCall{body: `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`})
	var resp struct {
		Result struct {
			Tools []map[string]any `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	var tool map[string]any
	for _, tl := range resp.Result.Tools {
		if tl["name"] == "get_request_status" {
			tool = tl
		}
	}
	if tool == nil {
		t.Fatal("get_request_status missing")
	}
	desc, _ := tool["description"].(string)
	for _, want := range []string{"30〜45", "最大 45", "finished", stateSucceeded, stateExpired} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description lacks %q: %s", want, desc)
		}
	}
	in := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)["wait_seconds"].(map[string]any)
	if _, ok := in["maximum"]; ok {
		t.Fatalf("wait_seconds must not have a schema maximum: %v", in)
	}
	outProps := tool["outputSchema"].(map[string]any)["properties"].(map[string]any)
	for _, want := range []string{"all_finished", "final_states", "wait"} {
		if _, ok := outProps[want]; !ok {
			t.Fatalf("output schema lacks %s", want)
		}
	}
	item := outProps["requests"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	if _, ok := item["finished"]; !ok {
		t.Fatal("request item lacks finished")
	}
}
