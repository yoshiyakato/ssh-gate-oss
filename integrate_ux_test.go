package main

import (
	"strings"
	"testing"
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
