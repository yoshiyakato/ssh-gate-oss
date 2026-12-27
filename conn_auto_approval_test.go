package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// u03: risk_reasons, single-quoted arguments and the connection
// auto-approval (docs/spec/phase9-ux.md).

func TestSingleQuotedReadOnlyArgumentsAreLow(t *testing.T) {
	cases := []struct {
		command string
		want    string
	}{
		{`cat '/var/log/my app.log'`, "Low"},
		{`cat '/etc/hosts'`, "Low"},
		{`grep -n 'a|b;c&d' '/srv/app dir/x.log'`, "Low"},
		{`find . -name '*.log'`, "Low"},
		{`ls -la '/tmp/a b' | head -n 5`, "Low"},
		{`head --lines=5 'x y'`, "Low"},
		// What the quotes hold still counts: find's -delete is found.
		{`find . '-delete'`, "High"},
		{`find '/srv' -name '*.tmp' -delete`, "High"},
		// A quoted command name or assignment is not read.
		{`'rm' -rf /`, "High"},
		{`'cat' x`, "High"},
		{`FOO='a b' ls`, "High"},
		{`r''m -rf /srv/data`, "High"},
		// Only simple quotes: unclosed, empty, backslash, !, control and
		// invisible characters, other quoting.
		{`cat 'x`, "High"},
		{`cat ''`, "High"},
		{`cat 'a\'`, "High"},
		{`cat 'a!b'`, "High"},
		{"cat 'a\tb'", "High"},
		{"cat 'a​b'", "High"},
		{`cat "x y"`, "High"},
		{`cat 'x' $HOME`, "High"},
		{`cat 'x' > /tmp/y`, "High"},
		{`cat 'a' "b"`, "High"},
		// The placeholder can never come from the agent.
		{`cat __sshgateq0__ 'ls'`, "High"},
		// Quoting does not make other commands Low.
		{`rm 'a b'`, "High"},
		{`sudo cat '/etc/shadow'`, "Medium"},
		{`touch 'a b'`, "Medium"},
	}
	for _, c := range cases {
		if got := classifyRisk(c.command); got != c.want {
			t.Errorf("classifyRisk(%q) = %s, want %s (reasons %v)", c.command, got, c.want, riskReasons(c.command))
		}
	}
	// AI session lines keep quotes High (phase7 §3.2 unchanged).
	if got := classifySessionLine(`cat '/var/log/x'`, sessionRiskState{}).Risk; got != "High" {
		t.Fatalf("AI session line with quotes = %s, want High", got)
	}
}

func TestRiskReasons(t *testing.T) {
	has := func(command string, part string) {
		t.Helper()
		for _, r := range riskReasons(command) {
			if strings.Contains(r, part) {
				return
			}
		}
		t.Errorf("riskReasons(%q) = %v, want one containing %q", command, riskReasons(command), part)
	}
	has("cat /etc/hosts", "cat は読み取り専用")
	has(`cat '/a b'`, "単一引用符")
	has("rm -rf /x", "rm は削除")
	has("python3 x.py", "python3 は任意のコード")
	has("echo $HOME", "$")
	has(`cat "x"`, `"`)
	has("sudo ls", "sudo で権限")
	has("frobnicate", "frobnicate は読み取り専用の許可一覧にない")
	has("ls &", "&")
	has("", "空のコマンド")
	if len(riskReasons("ls")) == 0 {
		t.Fatal("a Low command must still say why it is Low")
	}
}

// TestExecuteAndStatusCarryRiskReasons: execute_command, get_request_status
// and the GUI data all carry the reasons.
func TestExecuteAndStatusCarryRiskReasons(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	out, _ := callTool(t, app, "execute_command", `{"host":"lab","command":"cat \"/x\"","agent_name":"a"}`)
	if out["state"] != statePending || out["risk"] != "High" {
		t.Fatalf("unexpected: %v", out)
	}
	reasons, _ := out["risk_reasons"].([]any)
	if len(reasons) == 0 || !strings.Contains(reasons[0].(string), `"`) {
		t.Fatalf("execute_command risk_reasons = %v", out["risk_reasons"])
	}
	id := out["request_id"].(string)
	if st := statusOf(t, app, id, 0); st["risk_reasons"] == nil {
		t.Fatalf("get_request_status lacks risk_reasons: %v", st)
	}
	data := app.GetInitialData()
	if len(data.Requests) != 1 || len(data.Requests[0].RiskReasons) == 0 {
		t.Fatalf("GUI data lacks riskReasons: %+v", data.Requests)
	}
	// Memory itself never holds them (derived on the way out).
	if req, _ := app.findRequest(id); req.RiskReasons != nil {
		t.Fatalf("riskReasons stored in memory: %v", req.RiskReasons)
	}
}

func execOn(t *testing.T, app *App, host string, command string, extra map[string]any) map[string]any {
	t.Helper()
	args := map[string]any{"host": host, "command": command, "agent_name": "agent-x"}
	for k, v := range extra {
		args[k] = v
	}
	body, _ := json.Marshal(args)
	out, _ := callTool(t, app, "execute_command", string(body))
	return out
}

// TestConnAutoApprovalLetsSameConnectionLowRunUntilRevoked is the main flow:
// approve one Low request with 8 hours, then Low commands on that connection
// run at once (audited as auto:<id>), Medium/High and other connections still
// queue, and revoking stops it immediately.
func TestConnAutoApprovalLetsSameConnectionLowRunUntilRevoked(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	lab := addTrustedConnection(t, app, srv.Connection("lab"))
	addTrustedConnection(t, app, srv.Connection("other"))

	first := execOn(t, app, "lab", `cat '/etc/os-release'`, nil)
	if first["state"] != statePending || first["risk"] != "Low" {
		t.Fatalf("first request: %v", first)
	}
	r := app.ApproveCommandWithAutoApproval(first["request_id"].(string), "", 8)
	if !r.OK || r.AutoApproval != "granted" {
		t.Fatalf("approve with auto-approval: %+v", r)
	}
	grants := app.ListConnAutoApprovals()
	if len(grants) != 1 || grants[0].ConnectionID != lab.ID || grants[0].MaxRisk != "Low" || grants[0].Hours != 8 ||
		grants[0].SourceRequestID != first["request_id"] || grants[0].TargetFP != targetFingerprint(lab) {
		t.Fatalf("grant: %+v", grants)
	}
	if exp, _ := time.Parse(time.RFC3339, grants[0].ExpiresAt); exp.Sub(time.Now()) < 7*time.Hour || exp.Sub(time.Now()) > 8*time.Hour+time.Minute {
		t.Fatalf("expires_at %s is not 8 hours away", grants[0].ExpiresAt)
	}

	out := execOn(t, app, "lab", "echo hi", nil)
	if out["state"] != stateAutoSucceeded || out["auto_executed"] != true || out["decided_by"] != "auto:"+grants[0].ID ||
		out["auto_approval_id"] != grants[0].ID {
		t.Fatalf("Low on the same connection must auto-run: %v", out)
	}
	if req, _ := app.findRequest(out["request_id"].(string)); req.DecidedBy != decidedByAutoPrefix+grants[0].ID || req.Status != stateAutoSucceeded {
		t.Fatalf("auto run not recorded: %+v", req)
	}
	if got := app.ListConnAutoApprovals()[0].UseCount; got != 1 {
		t.Fatalf("use count = %d", got)
	}
	before := len(srv.Execs())
	for _, c := range []struct{ host, command string }{
		{"lab", "touch /tmp/x"},  // Medium
		{"lab", "rm -rf /tmp/x"}, // High
		{"other", "uptime"},      // another connection
	} {
		if o := execOn(t, app, c.host, c.command, nil); o["state"] != statePending {
			t.Fatalf("%s on %s must queue: %v", c.command, c.host, o)
		}
	}
	if o := execOn(t, app, "lab", "uptime", map[string]any{"force_queue": true}); o["state"] != statePending {
		t.Fatalf("force_queue must queue: %v", o)
	}
	if len(srv.Execs()) != before {
		t.Fatalf("queued commands ran: %v", srv.Execs()[before:])
	}

	if r := app.RevokeConnAutoApproval(grants[0].ID); !r.OK {
		t.Fatalf("revoke: %+v", r)
	}
	if o := execOn(t, app, "lab", "uptime", nil); o["state"] != statePending {
		t.Fatalf("after revoke Low must queue again: %v", o)
	}
	if len(app.ListConnAutoApprovals()) != 0 || len(app.GetInitialData().ConnAutoApprovals) != 0 {
		t.Fatal("revoked grant still listed")
	}
	if r := app.RevokeConnAutoApproval(grants[0].ID); r.OK || r.Code != "not_found" {
		t.Fatalf("second revoke: %+v", r)
	}
}

func TestConnAutoApprovalRefusals(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))

	high := execOn(t, app, "lab", "rm -rf /tmp/x", nil)
	if r := app.ApproveCommandWithAutoApproval(high["request_id"].(string), "", 8); r.OK || r.Code != "auto_high" || !r.Pending {
		t.Fatalf("High grant: %+v", r)
	}
	low := execOn(t, app, "lab", "uptime", nil)
	id := low["request_id"].(string)
	for _, hours := range []int{-1, 1, 12, 9999} {
		if r := app.ApproveCommandWithAutoApproval(id, "", hours); r.OK || r.Code != "invalid" {
			t.Fatalf("hours %d: %+v", hours, r)
		}
	}
	// Medium under the default write-op rule could never take effect.
	medium := execOn(t, app, "lab", "touch /tmp/x", nil)
	if r := app.ApproveCommandWithAutoApproval(medium["request_id"].(string), "", 24); r.OK || r.Code != "auto_rule" {
		t.Fatalf("Medium grant with the write-op rule on: %+v", r)
	}
	// Editing the command up to High is refused like any risk increase.
	if r := app.ApproveCommandWithAutoApproval(id, "rm -rf /tmp/y", 8); r.OK || r.Code != "risk_increased" {
		t.Fatalf("edit to High: %+v", r)
	}
	if len(srv.Execs()) != 0 || len(app.ListConnAutoApprovals()) != 0 {
		t.Fatalf("refused approvals ran or granted: execs=%v grants=%v", srv.Execs(), app.ListConnAutoApprovals())
	}
	for _, req := range []map[string]any{high, low, medium} {
		if got, _ := app.findRequest(req["request_id"].(string)); got.Status != statePending {
			t.Fatalf("%s left pending state: %s", got.ID, got.Status)
		}
	}
}

// TestConnAutoApprovalMediumCoversLowAndRespectsRules: with the write-op
// rule off a Medium grant covers Medium and Low, never High, and the sudo
// rule still queues sudo.
func TestConnAutoApprovalMediumCoversLowAndRespectsRules(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	addTrustedConnection(t, app, srv.Connection("lab"))
	setApprovalRules(app, false, true, true)
	medium := execOn(t, app, "lab", "touch /tmp/x", nil)
	if r := app.ApproveCommandWithAutoApproval(medium["request_id"].(string), "", 168); !r.OK {
		t.Fatalf("Medium grant: %+v", r)
	}
	if g := app.ListConnAutoApprovals(); len(g) != 1 || g[0].MaxRisk != "Medium" || g[0].Hours != 168 {
		t.Fatalf("grant: %+v", g)
	}
	for _, c := range []string{"echo hi", "touch /tmp/y"} {
		// The test server does not know touch: ran without approval is
		// what matters (auto_succeeded or auto_failed).
		if o := execOn(t, app, "lab", c, nil); o["auto_executed"] != true || o["state"] == statePending {
			t.Fatalf("%q must auto-run: %v", c, o)
		}
	}
	for _, c := range []string{"rm -rf /tmp/x", "sudo touch /tmp/z"} {
		if o := execOn(t, app, "lab", c, nil); o["state"] != statePending {
			t.Fatalf("%q must queue: %v", c, o)
		}
	}
}

// TestConnAutoApprovalStopsWhenTargetChangesAndExpires: a grant is pinned to
// user@host:port and ends at its expiry.
func TestConnAutoApprovalStopsWhenTargetChangesAndExpires(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	lab := addTrustedConnection(t, app, srv.Connection("lab"))
	first := execOn(t, app, "lab", "uptime", nil)
	if r := app.ApproveCommandWithAutoApproval(first["request_id"].(string), "", 8); !r.OK {
		t.Fatalf("grant: %+v", r)
	}
	// Move the clock past the expiry.
	app.now = func() time.Time { return time.Now().Add(8*time.Hour + time.Minute) }
	if _, ok := app.connAutoApprovalFor(lab, "Low", "uptime", false); ok {
		t.Fatal("expired grant still covers")
	}
	app.expireOverdue()
	app.now = time.Now
	if len(app.ListConnAutoApprovals()) != 0 {
		t.Fatal("expired grant still listed")
	}

	second := execOn(t, app, "lab", "uptime", nil)
	if r := app.ApproveCommandWithAutoApproval(second["request_id"].(string), "", 24); !r.OK {
		t.Fatalf("grant: %+v", r)
	}
	if _, ok := app.connAutoApprovalFor(lab, "Low", "uptime", false); !ok {
		t.Fatal("grant does not cover its own connection")
	}
	// The same connection ID pointing at another user@host:port.
	for _, edit := range []func(*Connection){
		func(c *Connection) { c.User = "someone-else" },
		func(c *Connection) { c.Port++ },
		func(c *Connection) { c.Host = "192.0.2.1" },
	} {
		moved := lab
		edit(&moved)
		if _, ok := app.connAutoApprovalFor(moved, "Low", "uptime", false); ok {
			t.Fatalf("grant still covers after the target changed to %s", targetFingerprint(moved))
		}
	}
}

// TestConnAutoApprovalPersists: an active grant survives a restart and a
// revoked one does not come back.
func TestConnAutoApprovalPersists(t *testing.T) {
	isolateEnv(t)
	srv := newSSHTestServer(t)
	app := NewApp()
	addTrustedConnection(t, app, srv.Connection("lab"))
	a := execOn(t, app, "lab", "uptime", nil)
	b := execOn(t, app, "lab", "hostname", nil)
	app.ApproveCommandWithAutoApproval(a["request_id"].(string), "", 8)
	app.ApproveCommandWithAutoApproval(b["request_id"].(string), "", 24)
	grants := app.ListConnAutoApprovals()
	if len(grants) != 2 {
		t.Fatalf("grants: %+v", grants)
	}
	app.RevokeConnAutoApproval(grants[1].ID)
	app.shutdown(t.Context())

	again := NewApp()
	t.Cleanup(func() { again.shutdown(t.Context()) })
	after := again.ListConnAutoApprovals()
	if len(after) != 1 || after[0].ID != grants[0].ID {
		t.Fatalf("after restart: %+v (before %+v)", after, grants)
	}
	// The memory keychain of the test does not survive the restart, so the
	// run itself fails; that it ran without approval is what is checked.
	if out := execOn(t, again, "lab", "uptime", nil); out["auto_executed"] != true || out["state"] == statePending {
		t.Fatalf("grant not effective after restart: %v", out)
	}
	if r := again.RevokeAllConnAutoApprovals(); !r.OK || len(again.ListConnAutoApprovals()) != 0 {
		t.Fatalf("revoke all: %+v", r)
	}
}

func TestConnAutoApprovalWebCalls(t *testing.T) {
	for _, m := range []string{"ApproveCommandWithAutoApproval", "RevokeConnAutoApproval", "RevokeAllConnAutoApprovals"} {
		if !webCallable[m].Audit {
			t.Errorf("%s must be audited on the Web", m)
		}
	}
	if _, ok := webCallable["ListConnAutoApprovals"]; !ok {
		t.Error("ListConnAutoApprovals not callable from the Web")
	}
	detail := webAutoApprovalDetail([]json.RawMessage{json.RawMessage(`"R1"`), json.RawMessage(`"cat /x"`), json.RawMessage(`24`)})
	if !strings.Contains(detail, "auto_hours=24") || strings.Contains(detail, "cat /x") {
		t.Fatalf("audit detail: %s", detail)
	}
	if !slices.Equal(autoApprovalHours, []int{8, 24, 168}) {
		t.Fatalf("hours: %v", autoApprovalHours)
	}
}
