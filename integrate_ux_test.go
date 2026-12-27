package main

import (
	"strings"
	"testing"
	"time"
)

// TestFileTransferRefusesConnAutoApproval: a connection auto-approval (u03)
// cannot be granted from a file transfer (u04). get_file is Medium, so without
// this check approving one "with auto-approval" would let Medium commands run
// unasked on that connection.
func TestFileTransferRefusesConnAutoApproval(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	writeRemote(t, sftpTestClient(t, server), "/data.bin", []byte("x"))

	out, isErr := callTool(t, app, "get_file", `{"host":"files","path":"/data.bin","agent_name":"claude"}`)
	if isErr || out["state"] != statePending {
		t.Fatalf("get_file answer: %v", out)
	}
	id := out["request_id"].(string)
	if r := app.ApproveCommandWithAutoApproval(id, "", 8); r.OK || r.Code != "auto_unsupported" || !r.Pending {
		t.Fatalf("auto-approval from a transfer: %+v", r)
	}
	if grants := app.ListConnAutoApprovals(); len(grants) != 0 {
		t.Fatalf("a grant was made: %+v", grants)
	}
	req, _ := app.findRequest(id)
	if req.Status != statePending {
		t.Fatalf("request left pending: %+v", req)
	}
	// The risk reason names the transfer, not a reading of its summary line.
	reasons := requestRiskReasons(req)
	if len(reasons) != 1 || !strings.Contains(reasons[0], "get_file") {
		t.Fatalf("reasons: %v", reasons)
	}
	if r := app.ApproveCommand(id, ""); !r.OK {
		t.Fatalf("plain approve: %+v", r)
	}
}

// TestExecuteCommandKeepsRedactAndApprovalTTL: execute_command takes redact
// (u04), approval_ttl (u05) and title/purpose (u07) on one queued request,
// and resubmit_request copies the redact patterns and labels to the copy.
func TestExecuteCommandKeepsRedactAndApprovalTTL(t *testing.T) {
	app := newTestApp(t)
	out, isErr := callTool(t, app, "execute_command",
		`{"host":"ローカル確認用","command":"uptime","agent_name":"a","approval_ttl":"1h","redact":["token=(\\S+)"],"title":"件名","purpose":"用途"}`)
	if isErr || out["state"] != statePending {
		t.Fatalf("execute: %v", out)
	}
	origID := out["request_id"].(string)
	orig, _ := app.findRequest(origID)
	if len(orig.Redact) != 1 || orig.Redact[0] != `token=(\S+)` {
		t.Fatalf("redact not kept: %+v", orig.Redact)
	}
	if got := ttlOf(t, out); got != time.Hour {
		t.Fatalf("ttl %s", got)
	}
	expireByClock(app, 2*time.Hour)
	res, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+origID+`","agent_name":"a"}`)
	if isErr || res["state"] != statePending {
		t.Fatalf("resubmit: %v", res)
	}
	copyReq, _ := app.findRequest(res["request_id"].(string))
	if len(copyReq.Redact) != 1 || copyReq.Redact[0] != `token=(\S+)` {
		t.Fatalf("resubmitted copy lost redact: %+v", copyReq.Redact)
	}
	if copyReq.Title != "件名" || copyReq.Purpose != "用途" {
		t.Fatalf("resubmitted copy lost title/purpose (u07): %+v", copyReq)
	}
	if res["queue_position"] == nil || res["queue_length"] == nil {
		t.Fatalf("resubmit answer has no queue position (u07): %v", res)
	}
}

// TestResubmitRefusesFileTransfer: a file transfer (u04) is not queued again
// as a shell command by resubmit_request (u05).
func TestResubmitRefusesFileTransfer(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	out, isErr := callTool(t, app, "get_file", `{"host":"files","path":"/data.bin","agent_name":"claude"}`)
	if isErr || out["state"] != statePending {
		t.Fatalf("get_file answer: %v", out)
	}
	id := out["request_id"].(string)
	expireByClock(app, 48*time.Hour)
	res, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+id+`","agent_name":"claude"}`)
	if !isErr || res["error_kind"] != "not_resubmittable" {
		t.Fatalf("resubmit of a transfer: %v", res)
	}
	app.mu.RLock()
	defer app.mu.RUnlock()
	for _, r := range app.requests {
		if r.ID != id && strings.HasPrefix(r.Command, "get_file ") {
			t.Fatalf("transfer summary queued as a command: %+v", r)
		}
	}
}

// TestAgentTokenMismatchOnTransferAndResubmit: put_file / get_file (u04) and
// resubmit_request (u05) follow u08: with an agent token a different
// agent_name is replaced by the token's name with a warning instead of an
// error. Both always wait for a human.
func TestAgentTokenMismatchOnTransferAndResubmit(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	token := issueAgentToken(t, app, "trusted")

	out, isErr := callToolAuth(t, app, token, "get_file", `{"host":"lab","path":"/a.txt","agent_name":"claude-code"}`)
	if isErr || out["state"] != statePending || out["requested_by"] != "trusted" {
		t.Fatalf("get_file: %v", out)
	}
	if w, _ := out["warning"].(string); !strings.Contains(w, `"trusted"`) || !strings.Contains(w, `"claude-code"`) {
		t.Fatalf("get_file warning: %v", out)
	}
	out, isErr = callToolAuth(t, app, token, "put_file", `{"host":"lab","path":"/b.txt","content":"x","agent_name":"claude-code"}`)
	if isErr || out["state"] != statePending || out["requested_by"] != "trusted" || out["warning"] == nil {
		t.Fatalf("put_file: %v", out)
	}

	out, _ = callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"uptime","approval_ttl":"1h"}`)
	id := out["request_id"].(string)
	expireByClock(app, 2*time.Hour)
	res, isErr := callToolAuth(t, app, token, "resubmit_request", `{"request_id":"`+id+`","agent_name":"claude-code"}`)
	if isErr || res["state"] != statePending || res["resubmitted_from"] != id {
		t.Fatalf("resubmit: %v", res)
	}
	if w, _ := res["warning"].(string); !strings.Contains(w, `"trusted"`) {
		t.Fatalf("resubmit warning: %v", res)
	}
	if len(srv.Execs()) != 0 {
		t.Fatalf("ran without approval: %v", srv.Execs())
	}
}
