package main

// Regression tests for the 16-seat final audit of v1.04 (2026-12-27): the
// blocking findings 1-4 and the minor findings 5-9 that were fixed.

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 1. A wrapper in front of an Android command must not hide the Android
// rules (it made pm uninstall etc. Medium, which approval bypass and the
// connection auto-approval let through).
func TestADBRiskThroughWrappers(t *testing.T) {
	high := []string{
		// every example the seats measured
		"env pm uninstall com.x",
		"command pm uninstall com.x",
		"timeout 5 pm uninstall com.x",
		"timeout 5 pm clear com.x",
		"nice pm uninstall com.x",
		"nice pm clear com.x",
		"env pm clear com.x",
		"nice svc power reboot",
		"nohup svc power reboot",
		"env wipe data",
		"nice wipe data",
		"env sm format x",
		"nohup am broadcast -a android.intent.action.MASTER_CLEAR",
		"env am broadcast -a android.intent.action.MASTER_CLEAR",
		"env toybox rm -rf /sdcard/x",
		"toybox nice pm clear com.x",
		"toybox env pm uninstall x",
		"cmd activity broadcast -a android.intent.action.MASTER_CLEAR",
		"run-as com.x rm -rf databases",
		// the other wrappers the generic analyzer knows
		"xargs pm uninstall",
		"echo com.x | xargs pm uninstall",
		"stdbuf -o0 pm clear com.x",
		"time pm uninstall com.x",
		"nice -n 5 pm uninstall com.x",
		"env -i FOO=1 svc power shutdown",
		"timeout -s KILL 5 sm partition disk:179,64 private",
		"ionice -c 3 pm clear com.x",
		"FOO=1 pm uninstall com.x",
		"nice nohup timeout 5 env pm uninstall com.x",
		"busybox rm -rf /sdcard/x",
		"busybox nice pm clear com.x",
		"/system/bin/toybox nice pm clear com.x",
		"nice toybox pm clear com.x",
		"toybox toybox pm uninstall com.x",
		"nice cmd package uninstall com.x",
		"cmd -w package uninstall com.x",
		"nice cmd activity broadcast -a android.intent.action.FACTORY_RESET",
		"env recovery --wipe_data",
		"nice vdc cryptfs enablecrypto",
		// run-as: inner command classified; unreadable forms are High
		"run-as com.x pm uninstall com.y",
		"run-as --user 10 com.x rm -rf files",
		"run-as com.x",
		"run-as --bogus com.x ls",
		"nice run-as com.x rm -rf databases",
		"run-as com.x sh -c id",
		"busybox sh -c id",
		"toybox sh -c id",
		"mksh -c id",
	}
	for _, command := range high {
		if got := classifyADBRisk(command); got != "High" {
			t.Errorf("%q: risk %s, want High", command, got)
		}
	}
	other := map[string]string{
		"env getprop ro.product.model":  "Medium", // a wrapper is never Low
		"nice pm list packages":         "Medium",
		"toybox ls /":                   "Low",
		"busybox ls /":                  "Low",
		"run-as com.x ls files":         "Medium",
		"cmd activity force-stop com.x": "Medium",
		"cmd package list packages":     "Low",
		"pm list packages":              "Low",
		"pm uninstall com.x":            "High",
	}
	for command, want := range other {
		if got := classifyADBRisk(command); got != want {
			t.Errorf("%q: risk %s, want %s", command, got, want)
		}
	}
	// The reasons name the Android rule, so the approval screen says why.
	if r := strings.Join(adbRiskReasons("nice pm uninstall com.x"), " / "); !strings.Contains(r, "Android の pm は High") {
		t.Fatalf("reasons: %s", r)
	}
	// RequireApprovalSudo follows (High = treated like sudo on adb).
	if !commandUsesSudoFor(Connection{Type: "ADB"}, "env pm uninstall com.x") {
		t.Fatal("commandUsesSudoFor")
	}
}

// 1. End to end: a Medium approval bypass and a Medium connection
// auto-approval do not run a wrapped pm uninstall.
func TestADBWrappedHighNeverBypassed(t *testing.T) {
	app := newADBTestApp(t)
	enableBearer(t, app)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	app.mu.Lock()
	app.mcp.RequireApprovalWriteOp = false
	app.mu.Unlock()
	app.setAgentApprovalBypass("trusted", true)
	token := issueAgentToken(t, app, "trusted")
	for _, command := range []string{"env pm uninstall com.example.app", "run-as com.example.app rm -rf databases", "toybox nice pm clear com.example.app"} {
		args, _ := json.Marshal(map[string]any{"host": "tc52", "command": command})
		out, _ := callToolAuth(t, app, token, "execute_command", string(args))
		if out["risk"] != "High" || out["state"] != statePending || out["auto_executed"] != false {
			t.Fatalf("%q under a Medium bypass: %v", command, out)
		}
	}
	// A Medium connection auto-approval does not cover it either.
	other := issueAgentToken(t, app, "other")
	out, _ := callToolAuth(t, app, other, "execute_command", `{"host":"tc52","command":"input tap 10 10"}`)
	if r := app.ApproveCommandWithAutoApproval(out["request_id"].(string), "", 8); !r.OK {
		t.Fatalf("grant: %+v", r)
	}
	out, _ = callToolAuth(t, app, other, "execute_command", `{"host":"tc52","command":"getprop ro.product.model"}`)
	if out["state"] != stateAutoSucceeded {
		t.Fatalf("grant not active: %v", out)
	}
	out, _ = callToolAuth(t, app, other, "execute_command", `{"host":"tc52","command":"nohup svc power reboot"}`)
	if out["risk"] != "High" || out["state"] != statePending {
		t.Fatalf("wrapped reboot under a grant: %v", out)
	}
}

// 2. A grant the human raised to High still queues adb install / uninstall
// and a push from a gate-PC path (phase8-adb.md §6.1: never bypassable).
func TestADBForcedHighBypassStillQueuesInstallUninstallLocalPush(t *testing.T) {
	app := newADBTestApp(t)
	enableBearer(t, app)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	token := issueAgentToken(t, app, "trusted")
	app.setAgentApprovalBypass("trusted", true)
	if r := app.SetAgentBypassMaxRisk("trusted", "High"); !r.OK {
		t.Fatalf("max risk: %+v", r)
	}
	apk := base64.StdEncoding.EncodeToString([]byte("PK\x03\x04 fake apk"))
	// A real absolute path on every OS (Windows has no /etc/hostname).
	local := filepath.Join(t.TempDir(), "hostname")
	if err := os.WriteFile(local, []byte("h\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	localJSON, _ := json.Marshal(local)
	calls := map[string]string{
		"adb_uninstall":        `{"host":"tc52","package":"com.example.app"}`,
		"adb_push":             `{"host":"tc52","local_path":` + string(localJSON) + `,"remote_path":"/sdcard/h"}`,
		"adb_install (base64)": `{"host":"tc52","apk_base64":"` + apk + `"}`,
	}
	for label, args := range calls {
		tool, _, _ := strings.Cut(label, " ")
		out, _ := callToolAuth(t, app, token, tool, args)
		if out["state"] != statePending || out["auto_executed"] != false {
			t.Fatalf("%s under a forced High bypass: %v", label, out)
		}
	}
	// A malformed directive sent as a command waits as well.
	out, _ := callToolAuth(t, app, token, "execute_command", `{"host":"tc52","command":"#adb uninstall"}`)
	if out["state"] != statePending || out["auto_executed"] != false {
		t.Fatalf("malformed directive under a forced High bypass: %v", out)
	}
	// The forced grant still covers what it is for: a High shell command.
	out, _ = callToolAuth(t, app, token, "execute_command", `{"host":"tc52","command":"pm clear com.example.app"}`)
	if out["auto_executed"] != true {
		t.Fatalf("forced High shell command: %v", out)
	}
	// Directly, for every kind.
	conn := Connection{Type: "ADB", AdbSerial: "x"}
	sha := strings.Repeat("a", 64)
	for command, want := range map[string]bool{
		"#adb install upload:" + sha:             true,
		"#adb uninstall com.x":                   true,
		"#adb push /etc/passwd /sdcard/a":        true,
		"#adb push upload:" + sha + " /sdcard/a": false,
		"#adb pull /sdcard/a":                    false,
		"#adb bogus":                             true,
		"pm uninstall com.x":                     false, // shell: the forced grant decides
	} {
		if got := adbAlwaysHumanDirective(conn, command); got != want {
			t.Errorf("adbAlwaysHumanDirective(%q) = %v, want %v", command, got, want)
		}
	}
	if adbAlwaysHumanDirective(Connection{Type: "SSH"}, "#adb uninstall com.x") {
		t.Fatal("SSH comment line treated as a directive")
	}
}

// 3. PEM private key blocks are redacted whole in notifications, also when
// the block never ends.
func TestNoticeCommandRedactsPEM(t *testing.T) {
	body := "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW"
	cases := map[string]string{
		"terminated":   "cat > k <<'EOF'\n-----BEGIN OPENSSH PRIVATE KEY-----\n" + body + "\n" + body + "\n-----END OPENSSH PRIVATE KEY-----\nEOF\nchmod 600 k",
		"unterminated": "cat > k <<'EOF'\n-----BEGIN OPENSSH PRIVATE KEY-----\n" + body + "\n" + body,
		"one line":     "echo '-----BEGIN RSA PRIVATE KEY----- " + body + " -----END RSA PRIVATE KEY-----' > k",
		"cut header":   "printf '%s' '-----BEGIN EC PRIVATE KEY " + body,
		"long":         "cat > k <<'EOF'\n-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(body+"\n", 200) + "-----END PRIVATE KEY-----\nEOF",
	}
	for name, command := range cases {
		got := noticeCommand(command)
		if strings.Contains(got, "b3BlbnNzaC1r") || strings.Contains(got, body[:20]) {
			t.Errorf("%s: key text in the notice: %q", name, got)
		}
		if !strings.Contains(got, "[REDACTED:private_key:") {
			t.Errorf("%s: no private_key mark: %q", name, got)
		}
	}
	// Text around the block stays readable and other secrets are masked.
	got := noticeCommand(cases["terminated"] + " && echo ghp_abcdefghijklmnopqrstuvwxyz0123")
	if !strings.HasPrefix(got, "cat > k <<'EOF' [REDACTED:private_key:") || strings.Contains(got, "ghp_abcdefghijklmnopqrstuvwxyz0123") {
		t.Fatalf("around the block: %q", got)
	}
	if !strings.Contains(got, "EOF chmod 600 k") {
		t.Fatalf("text after the block lost: %q", got)
	}
}

// 3. End to end: the webhook card (title, summary, facts) carries no key.
func TestPendingWebhookRedactsPEM(t *testing.T) {
	app := newTestApp(t)
	addTestConnection(t, app, Connection{Name: "lab", Host: "127.0.0.1", Port: 22, User: "u"})
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- string(body)
	}))
	defer srv.Close()
	settings := app.GetInitialData().MCP
	settings.NotifyWebhookURL = srv.URL + "/hook"
	if r := app.SaveMCPSettings(settings); !r.OK {
		t.Fatalf("save: %s", r.Message)
	}
	keyBody := "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW"
	args, _ := json.Marshal(map[string]any{"host": "lab", "agent_name": "agent-a",
		"command": "cat > k <<'EOF'\n-----BEGIN OPENSSH PRIVATE KEY-----\n" + keyBody + "\n" + keyBody})
	callTool(t, app, "execute_command", string(args))
	select {
	case text := <-got:
		if strings.Contains(text, "b3BlbnNzaC1r") || !strings.Contains(text, "REDACTED:private_key") {
			t.Fatalf("webhook card: %s", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook not called")
	}
}

// 5. put_file / get_file: a client_request_id reused for a different
// transfer (or for another tool) is an idempotency_conflict.
func TestFileTransferIdempotencyConflict(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	addTrustedConnection(t, app, server.Connection("files2"))
	base := map[string]any{"host": "files", "path": "/x", "content": "abc", "agent_name": "a", "client_request_id": "k1"}
	call := func(tool string, change map[string]any) (map[string]any, bool) {
		args := map[string]any{}
		for k, v := range base {
			args[k] = v
		}
		for k, v := range change {
			if v == nil {
				delete(args, k)
			} else {
				args[k] = v
			}
		}
		raw, _ := json.Marshal(args)
		return callTool(t, app, tool, string(raw))
	}
	first, _ := call("put_file", nil)
	again, _ := call("put_file", map[string]any{"reason": "retry"})
	if again["request_id"] != first["request_id"] || again["deduplicated"] != true {
		t.Fatalf("same transfer retry: %v", again)
	}
	for label, change := range map[string]map[string]any{
		"content":   {"content": "abd"},
		"path":      {"path": "/y"},
		"overwrite": {"overwrite": true},
		"host":      {"host": "files2"},
	} {
		out, isErr := call("put_file", change)
		if !isErr || out["error_kind"] != "idempotency_conflict" || out["existing_request_id"] != first["request_id"] {
			t.Fatalf("put_file with another %s: %v", label, out)
		}
	}
	out, isErr := call("get_file", map[string]any{"content": nil})
	if !isErr || out["error_kind"] != "idempotency_conflict" {
		t.Fatalf("get_file with a put_file key: %v", out)
	}
	// A key first used by execute_command conflicts with put_file too.
	callTool(t, app, "execute_command", `{"host":"files","command":"ls","agent_name":"a","client_request_id":"k2"}`)
	out, isErr = call("put_file", map[string]any{"client_request_id": "k2"})
	if !isErr || out["error_kind"] != "idempotency_conflict" {
		t.Fatalf("put_file with an execute_command key: %v", out)
	}
	// get_file retry with the same path deduplicates.
	g1, _ := call("get_file", map[string]any{"content": nil, "client_request_id": "k3"})
	g2, _ := call("get_file", map[string]any{"content": nil, "client_request_id": "k3"})
	if g2["request_id"] != g1["request_id"] || g2["deduplicated"] != true {
		t.Fatalf("get_file retry: %v", g2)
	}
}

// 6. No connection auto-approval on an adb connection without a serial or a
// wireless address (adb:auto).
func TestADBUnboundRefusesConnAutoApproval(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	unbound := addADBConnection(t, app, "any", "", f)
	app.mu.Lock()
	app.mcp.RequireApprovalWriteOp = false
	app.mu.Unlock()
	out := execADB(t, app, "any", "input tap 10 10")
	id := out["request_id"].(string)
	r := app.ApproveCommandWithAutoApproval(id, "", 8)
	if r.OK || r.Code != "auto_unsupported" || !r.Pending || !strings.Contains(r.Message, "シリアル") {
		t.Fatalf("grant on adb:auto: %+v", r)
	}
	if n := len(app.ListConnAutoApprovals()); n != 0 {
		t.Fatalf("grants: %d", n)
	}
	if req, _ := app.findRequest(id); req.Status != statePending {
		t.Fatalf("request left pending: %s", req.Status)
	}
	// A grant that exists anyway (made before) never matches adb:auto.
	app.mu.Lock()
	app.connAutoApprovals = append(app.connAutoApprovals, ConnAutoApproval{ID: "AUTO-x", ConnectionID: unbound.ID, TargetFP: "adb:auto",
		MaxRisk: "Medium", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)})
	app.mu.Unlock()
	if _, ok := app.connAutoApprovalFor(unbound, "Low", "getprop", false); ok {
		t.Fatal("adb:auto matched a grant")
	}
	if _, err := app.grantConnAutoApproval(CommandRequest{ID: id}, unbound, "Low", 8); err == nil {
		t.Fatal("grantConnAutoApproval on adb:auto")
	}
}

// 7. ListADBDevices runs only adb: no other program path from the editor
// form (also reachable over the Web admin, where it is audited).
func TestListADBDevicesRestrictsPath(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	for _, p := range []string{"/bin/sh", "/usr/bin/python3", `C:\Windows\System32\cmd.exe`, "rm", "/tmp/adb/evil"} {
		list := app.ListADBDevices(p)
		if list.OK || list.ADB.Found || !strings.Contains(list.Message, "adb") {
			t.Fatalf("%s: %+v", p, list)
		}
	}
	// A saved connection's adbPath is allowed (the test binary here).
	if list := app.ListADBDevices(f.path); list.OK {
		t.Fatalf("unsaved non-adb path ran: %+v", list)
	}
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	if list := app.ListADBDevices(f.path); !list.OK || len(list.Devices) != 1 {
		t.Fatalf("saved adbPath: %+v", list)
	}
	for p, want := range map[string]bool{"adb": true, "/opt/platform-tools/adb": true, "/x/adbx": false, "/x/adb/sh": false} {
		if got := adbProgramName(p); got != want {
			t.Errorf("adbProgramName(%q) = %v", p, got)
		}
	}
	if spec, ok := webCallable["ListADBDevices"]; !ok || !spec.Audit {
		t.Fatal("ListADBDevices is not audited on the Web")
	}
}

// 8. next_action of an expired request does not send the agent to
// resubmit_request when that would answer not_resubmittable / not_found.
func TestExpiredNextActionByKind(t *testing.T) {
	sha := strings.Repeat("b", 64)
	cases := []struct {
		req    CommandRequest
		aiLine bool
		want   string
	}{
		{CommandRequest{Command: "ls"}, false, "resubmit_request"},
		{CommandRequest{Command: "put_file /x", Transfer: &FileTransfer{Direction: transferPut}}, false, "put_file / get_file again"},
		{CommandRequest{Command: "get_file /x", Transfer: &FileTransfer{Direction: transferGet}}, false, "put_file / get_file again"},
		{CommandRequest{Command: "#adb install upload:" + sha, TargetFP: "adb:X"}, false, "call the tool again with the content"},
		{CommandRequest{Command: "#adb push upload:" + sha + " /sdcard/a", TargetFP: "adb:X"}, false, "call the tool again with the content"},
		{CommandRequest{Command: "#adb push /etc/hostname /sdcard/a", TargetFP: "adb:X"}, false, "resubmit_request"},
		{CommandRequest{Command: "#adb uninstall com.x", TargetFP: "adb:X"}, false, "resubmit_request"},
		{CommandRequest{Command: "ls", SessionID: "AIS-1"}, false, "send_line again"},
		{CommandRequest{Command: "ls"}, true, "send_line again"},
	}
	for _, c := range cases {
		got := expiredNextAction(c.req, c.aiLine)
		if !strings.Contains(got, c.want) {
			t.Errorf("%q (ai=%v): %q, want %q", c.req.Command, c.aiLine, got, c.want)
		}
		if c.want != "resubmit_request" && strings.Contains(got, "call resubmit_request") {
			t.Errorf("%q: still suggests resubmit_request: %q", c.req.Command, got)
		}
	}
	view := requestView(CommandRequest{ID: "REQ-1", Status: stateExpired, Command: "get_file /x", Transfer: &FileTransfer{Direction: transferGet}}, false)
	if !strings.Contains(view["next_action"].(string), "get_file again") {
		t.Fatalf("view: %v", view)
	}
}

// 9. dumpsys subcommands that change the device are not Low.
func TestADBDumpsysStateChangesNotLow(t *testing.T) {
	medium := []string{
		"dumpsys deviceidle whitelist +com.x",
		"dumpsys deviceidle whitelist -com.x",
		"dumpsys deviceidle tempwhitelist com.x",
		"dumpsys deviceidle force-idle",
		"dumpsys deviceidle unforce",
		"dumpsys deviceidle step",
		"dumpsys deviceidle enable",
		"dumpsys deviceidle disable",
		"dumpsys battery set level 5",
		"dumpsys battery unplug",
		"dumpsys battery reset",
		"dumpsys batterystats --reset",
		"dumpsys batterystats --enable full-wake-history",
		"dumpsys jobscheduler run -f com.x 1",
		"dumpsys usagestats set-standby-bucket com.x rare",
		"dumpsys activity service com.x +foo",
		"nice dumpsys battery unplug",
	}
	for _, command := range medium {
		if got := classifyADBRisk(command); riskRank[got] < riskRank["Medium"] {
			t.Errorf("%q: risk %s, want at least Medium", command, got)
		}
	}
	for _, command := range []string{"dumpsys", "dumpsys battery", "dumpsys deviceidle", "dumpsys meminfo com.x", "dumpsys package com.x", "dumpsys activity activities", "dumpsys -l", "dumpsys batterystats --charged"} {
		if got := classifyADBRisk(command); got != "Low" {
			t.Errorf("%q: risk %s, want Low", command, got)
		}
	}
}

// Recheck of the final audit: more programs that run their arguments as a
// command (setsid, taskset, chrt, ...) are wrappers, and a later word that
// is a High command makes an unknown command High (both SSH and adb).
func TestMoreExecWrappersStayHigh(t *testing.T) {
	both := []string{
		"setsid rm -rf /",
		"setsid rm -rf /sdcard",
		"setsid -f rm -rf /",
		"taskset 1 rm -rf /",
		"taskset -c 0,1 rm -rf /",
		"chrt 1 reboot",
		"chrt -f 10 rm -rf /",
		"chroot / rm -rf x",
		"chroot /mnt",
		"nsenter -t 1 -m rm -rf x",
		"nsenter -t 1 -a",
		"unshare -m rm -rf x",
		"unshare -r",
		"flock /tmp/l rm -rf x",
		"flock -c id /tmp/l",
		"flock /tmp/l -c id",
		"logwrapper rm -rf x",
		"toolbox rm -rf x",
		"watch -n 1 rm -rf x",
		"strace -f rm -rf x",
		"strace -o /tmp/t -f rm -rf x",
		"ltrace rm -rf x",
		"sg wheel rm -rf x",
		"sg wheel -c id",
		"newgrp wheel",
		"runuser -u root -- rm -rf x",
		"runuser root -c id",
		"runuser -l root",
		"su -c id",
		"setpriv --reuid 0 rm -rf x",
		"setpriv -d",
		"prlimit --nofile=10 rm -rf x",
		"prlimit -n10 rm -rf x",
		"systemd-run --user rm -rf x",
		"systemd-run -S",
		"script -c id",
		"nice setsid taskset 1 rm -rf x",
		"setsid --bogus ls",
		// the later-word fallback: a program the classifier does not know
		"unknowncmd rm -rf /",
		"unknowncmd dd if=/dev/zero of=/dev/sda",
		"unknowncmd /bin/rm -rf /",
		"unknowncmd sh -c id",
		"unknowncmd mkfs.ext4 /dev/sda1",
		"unknowncmd shutdown -h now",
	}
	adbOnly := []string{
		"setsid pm uninstall com.x",
		"taskset 1 pm uninstall com.x",
		"chrt 1 svc power reboot",
		"toybox setsid pm uninstall com.x",
		"run-as com.x setsid rm -rf d",
		"chroot / pm clear com.x",
		"nsenter -t 1 -m pm uninstall com.x",
		"unshare -m svc power shutdown",
		"flock /data/l pm uninstall com.x",
		"logwrapper pm uninstall com.x",
		"toolbox pm uninstall com.x",
		"toolbox setsid pm clear com.x",
		"watch pm clear com.x",
		"strace -f pm uninstall com.x",
		"ltrace svc power reboot",
		"setpriv --reuid 0 wipe data",
		"prlimit --nofile=10 sm format x",
		"systemd-run am broadcast -a android.intent.action.MASTER_CLEAR",
		"unknowncmd pm uninstall com.x",
		"unknowncmd svc power reboot",
		"unknowncmd cmd power reboot",
		"unknowncmd setprop sys.powerctl reboot",
		"input text x pm uninstall com.x",
		"cmd power reboot",
		"cmd power shutdown",
		"cmd -w power reboot",
		"setprop sys.powerctl reboot",
		"setprop sys.powerctl shutdown",
		"nice setprop sys.powerctl reboot",
	}
	for _, c := range both {
		if got := classifyRisk(c); got != "High" {
			t.Errorf("ssh %q: %s, want High", c, got)
		}
		if got := classifyADBRisk(c); got != "High" {
			t.Errorf("adb %q: %s, want High", c, got)
		}
	}
	for _, c := range adbOnly {
		if got := classifyADBRisk(c); got != "High" {
			t.Errorf("adb %q: %s, want High", c, got)
		}
	}
	// Plain reads stay Low; a wrapper around a read is Medium, not High.
	for c, want := range map[string]string{
		"ls /":                      "Low",
		"cat '/var/log/my app.log'": "Low",
		"git log --grep reboot":     "Low",
		"setsid ls":                 "Medium",
		"taskset 1 ls":              "Medium",
		"strace -c ls":              "Medium",
		"make install":              "Medium",
		"sort -o out.txt in.txt":    "Medium",
		"unknowncmd --rm x":         "Medium",
		"runuser -u nobody -- id":   "Medium",
		"prlimit --nofile=10 ls":    "Medium",
	} {
		if got := classifyRisk(c); got != want {
			t.Errorf("ssh %q: %s, want %s", c, got, want)
		}
	}
	for c, want := range map[string]string{
		"getprop ro.product.model": "Low",
		"setprop persist.x 1":      "Medium",
		"cmd power stayon true":    "Medium",
		"setsid getprop":           "Medium",
		"toolbox ls /":             "Low",
	} {
		if got := classifyADBRisk(c); got != want {
			t.Errorf("adb %q: %s, want %s", c, got, want)
		}
	}
	// Privileged wrappers count as sudo for RequireApprovalSudo.
	if !commandUsesSudo("runuser -u nobody -- id") || !commandUsesSudo("nsenter -t 1 -m id") {
		t.Fatal("privileged wrappers not treated as sudo")
	}
	// A segment with very many command-like words is High (bounded work).
	if got := classifyRisk("unknowncmd" + strings.Repeat(" chmod x", laterHighChecks+1)); got != "High" {
		t.Fatalf("many names: %s", got)
	}
}

// Second recheck: a quoted argument handed to sh -c (watch without -x, sg)
// or to a program that may run it (ssh host '…', tmux new '…', foo -c '…')
// is read as a shell line; name lookups (man rm, git grep reboot) stay as
// before; am REBOOT / SHUTDOWN intents are High.
func TestQuotedCommandsInsideArgumentsStayHigh(t *testing.T) {
	high := []string{
		"watch 'rm -rf /x'",
		"watch -n1 'rm -rf /x'",
		"watch -n 1 'rm -rf /x'",
		"watch -n1 'systemctl stop sshd'",
		"watch echo 'a; rm -rf /'",
		"watch -d -n1 'ls; reboot'",
		"sg grp 'rm -rf /'",
		"sg grp rm -rf /",
		"capsh -- -c 'rm -rf /'",
		"tmux new 'rm -rf /'",
		"parallel 'rm -rf {}' ::: /",
		"ssh localhost 'rm -rf /'",
		"ssh -p 22 host 'systemctl stop sshd'",
		"foo -c 'rm -rf /'",
		"foo 'echo a | sh'",
		"nice 'rm -rf /x'",
		"watch -x sh -c 'rm -rf /x'",
	}
	for _, c := range high {
		if got := classifyRisk(c); got != "High" {
			t.Errorf("ssh %q: %s, want High", c, got)
		}
	}
	notHigh := map[string]string{
		"grep 'rm -rf' /var/log/x":  "Low", // a pattern is read, not run
		"grep -r 'reboot now' /etc": "Low",
		"cat '/var/log/my app.log'": "Low",
		"echo 'rm -rf /'":           "Low",
		"watch -x echo 'rm -rf /x'": "Medium", // -x: no sh -c, echo prints it
		"watch -n1 'df -h'":         "Medium",
		"watch 'ls /tmp'":           "Medium",
		"sg grp 'ls /'":             "Medium",
		"ssh localhost 'uptime'":    "Medium",
		"tmux new 'top -b'":         "Medium",
		"man rm":                    "Medium",
		"man passwd":                "Medium",
		"type rm":                   "Medium",
		"git grep reboot":           "Medium",
		"dpkg -l kill":              "Medium",
		"apt show passwd":           "Medium",
		"whatis dd":                 "Medium",
		"apropos rm":                "Medium",
		"locate rm":                 "Medium",
		"man 'rm -rf'":              "Medium",
	}
	for c, want := range notHigh {
		if got := classifyRisk(c); got != want {
			t.Errorf("ssh %q: %s, want %s", c, got, want)
		}
	}
	// Options that start a program are not name lookups.
	for _, c := range []string{"man -P rm passwd", "git grep -Orm reboot", "man --pager=sh rm"} {
		if got := classifyRisk(c); got != "High" {
			t.Errorf("ssh %q: %s, want High", c, got)
		}
	}
	for _, c := range []string{
		"am start -a android.intent.action.REBOOT",
		"am broadcast -a android.intent.action.ACTION_SHUTDOWN",
		"am start -a com.android.internal.intent.action.REQUEST_SHUTDOWN",
		"cmd activity start -a android.intent.action.REBOOT",
		"nice am broadcast -a android.intent.action.ACTION_SHUTDOWN",
	} {
		if got := classifyADBRisk(c); got != "High" {
			t.Errorf("adb %q: %s, want High", c, got)
		}
	}
	if got := classifyADBRisk("am start -a android.intent.action.VIEW"); got != "Medium" {
		t.Errorf("am start VIEW: %s", got)
	}
}

// Third recheck: a generic rule instead of examples. For a command not on
// the read-only list, any argument (whole, after '=', after a short option
// letter) with shell metacharacters is High, and one with spaces is read as
// a shell line; options that launch a program (man -P, git grep -O, git -c
// core.pager, ssh -o ProxyCommand) are High whatever their value.
func TestHiddenCommandsInArgumentsGenericRule(t *testing.T) {
	high := []string{
		// (1) quoted words without spaces
		"ssh host 'id;reboot'",
		"ssh host ';reboot'",
		"ssh host 'id&&reboot'",
		"ssh host 'id|sh'",
		"ssh host '$(reboot)'",
		"ssh host '`reboot`'",
		"ssh host 'rm${IFS}-rf${IFS}/x'",
		"ssh host 'rm$IFS-rf$IFS/x'",
		"ssh host '(reboot)'",
		"tmux new 'id;reboot'",
		"tmux new-session -d 'id&&reboot'",
		"screen -dm 'id;reboot'",
		"capsh -- -c 'id;reboot'",
		"foo -c 'id;shutdown'",
		"foo 'a>b'",
		"foo '{x}'",
		// (2) option-attached values
		"foo --cmd='rm -rf /'",
		"foo -e'rm -rf /'",
		"ssh -o 'ProxyCommand=rm -rf /' host",
		"ssh -oProxyCommand='id;reboot' host",
		"git -c core.pager='rm -rf /' grep x",
		"man --pager='rm -rf /' ls",
		"man -H'rm -rf /' ls",
		"man --html='rm -rf /' ls",
		"man --pag='rm -rf /' ls",
		"git grep -O'rm -rf /' x",
		"git grep --open-files-in-pager='rm -rf /' x",
		"git grep --open='rm -rf /' x",
		// launch options are High whatever the value
		"man -P less ls",
		"man --pager=less ls",
		"man -H ls",
		"man --html=firefox ls",
		"git grep -O x",
		"git grep -Ovim x",
		"git grep --open-files-in-pager x",
		"git -c core.pager=less log",
		"git -c core.sshCommand=ssh fetch",
		"git -ccore.pager=less log",
		"git -c alias.x=!id x",
		"ssh -o ProxyCommand=nc host",
		"ssh -o 'ProxyCommand nc' host",
		"ssh -oLocalCommand=id host",
		"ssh -o PermitLocalCommand=yes host",
		"ssh -F cfg host",
		"scp -o ProxyCommand=nc a host:b",
	}
	for _, c := range high {
		if got := classifyRisk(c); got != "High" {
			t.Errorf("ssh %q: %s, want High", c, got)
		}
	}
	stays := map[string]string{
		"grep 'rm -rf' /var/log/x":            "Low",
		"grep 'a|b' f":                        "Low",
		"grep -E '(a|b)$' f":                  "Low",
		"echo 'rm -rf /'":                     "Low",
		"echo 'a;b'":                          "Low",
		"cat '/var/log/my app.log'":           "Low",
		"git log --grep 'fix (x)'":            "Low",
		"ssh host 'id'":                       "Medium",
		"ssh host 'ls -la /tmp'":              "Medium",
		"ssh -o ConnectTimeout=5 host uptime": "Medium",
		"ssh -p 22 host uptime":               "Medium",
		"git -c color.ui=always grep x":       "Medium",
		"git grep -n reboot":                  "Medium",
		"man ls":                              "Medium",
		"man 5 passwd":                        "Medium",
		"man 'id;reboot'":                     "Medium", // a page name is looked up, not run
		"git commit -m 'fix rm; reboot (x)'":  "Medium",
		"git commit -am 'a && b'":             "Medium",
		"git commit --message='$(x) | y'":     "Medium",
		"git commit -m reboot":                "Medium",
		"git tag -a v1 -m 'release (1)'":      "Medium",
		"git merge -m 'merge; x' dev":         "Medium",
		"docker run -e 'A=b c' img":           "Medium",
		"sed -i 's/a/b/' f":                   "Medium",
	}
	for c, want := range stays {
		if got := classifyRisk(c); got != want {
			t.Errorf("ssh %q: %s, want %s", c, got, want)
		}
	}
	// The git message exemption covers only the message.
	if got := classifyRisk("git commit -m x 'id;reboot'"); got != "High" {
		t.Errorf("git commit with a second quoted word: %s", got)
	}
}
