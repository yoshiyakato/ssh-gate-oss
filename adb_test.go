package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// ---- unit ------------------------------------------------------------------

func TestParseADBDevices(t *testing.T) {
	out := "* daemon not running; starting now at tcp:5037\n* daemon started successfully\n" +
		"List of devices attached\n" +
		"20123B4567\tdevice usb:1-1 product:TC52 model:TC52 device:TC52 transport_id:3\n" +
		"FZN1-0001      device usb:1-2 product:FZ_N1 model:FZ_N1 device:FZ_N1 transport_id:4\r\n" +
		"emulator-5554\tunauthorized usb:1-3 transport_id:5\n" +
		"XYZ\tno permissions (missing udev rules?); see [http://developer.android.com/tools/device.html] usb:1-4\n\n"
	got := parseADBDevices(out)
	if len(got) != 4 {
		t.Fatalf("devices: %+v", got)
	}
	if got[0].Serial != "20123B4567" || got[0].Model != "TC52" || got[0].TransportID != "3" || got[0].State != "device" {
		t.Fatalf("first: %+v", got[0])
	}
	if got[1].Serial != "FZN1-0001" || got[1].Model != "FZ_N1" {
		t.Fatalf("second: %+v", got[1])
	}
	if got[2].State != "unauthorized" || got[3].State != "no permissions" {
		t.Fatalf("states: %+v", got)
	}
}

func TestADBDirectiveRoundTrip(t *testing.T) {
	abs := "/opt/apks/app.apk"
	if runtime.GOOS == "windows" {
		abs = `C:\apks\my app.apk`
	}
	sha := strings.Repeat("ab", 32)
	for _, op := range []adbOp{
		{kind: "install", flags: []string{"-r", "-g"}, src: abs},
		{kind: "install", src: "upload:" + sha},
		{kind: "uninstall", flags: []string{"-k"}, pkg: "com.example.app"},
		{kind: "push", src: "upload:" + sha, remote: "/sdcard/Download/a b.txt"},
		{kind: "pull", remote: "/sdcard/x.log"},
		{kind: "screencap"},
		{kind: "logcat", lines: 20, filters: []string{"ActivityManager:I", "*:S"}},
	} {
		text := op.String()
		back, err := parseADBDirective(text)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if back.String() != text {
			t.Fatalf("round trip %q -> %q", text, back.String())
		}
	}
	for _, bad := range []string{
		"#adb", "#adb format", "#adb install relative.apk", "#adb install /x/notapk.zip",
		"#adb uninstall 'com.x'", "#adb uninstall com", "#adb push upload:zz /sdcard/x",
		"#adb push upload:" + sha + " relative", "#adb pull /sdcard/$(id)", "#adb pull /sdcard/dir/",
		"#adb screencap now", "#adb logcat -t 0", "#adb logcat -t 99999", "#adb logcat foo;rm",
		"#adb pull \"/sdcard/x", "#adb pull /sdcard/a\nb",
	} {
		if _, err := parseADBDirective(bad); err == nil {
			t.Fatalf("%q parsed", bad)
		}
		if risk := classifyADBRisk(bad); risk != "High" {
			t.Fatalf("invalid %q risk %s", bad, risk)
		}
	}
}

func TestClassifyADBRisk(t *testing.T) {
	sha := strings.Repeat("0f", 32)
	cases := map[string]string{
		"getprop ro.product.model":        "Low",
		"dumpsys battery":                 "Low",
		"dumpsys battery set level 5":     "Medium",
		"pm list packages":                "Low",
		"pm path com.example":             "Low",
		"cmd package list packages":       "Low",
		"ls /sdcard":                      "Low",
		"cat /proc/cpuinfo":               "Low",
		"logcat -d":                       "Low",
		"logcat":                          "Medium",
		"logcat -c":                       "Medium",
		"settings get global adb_enabled": "Low",
		"settings put global stay_on_while_plugged_in 3":     "Medium",
		"am force-stop com.example":                          "Medium",
		"input tap 100 200":                                  "Medium",
		"pm uninstall com.example":                           "High",
		"pm clear com.example":                               "High",
		"cmd package uninstall com.example":                  "High",
		"rm -rf /sdcard/x":                                   "High",
		"reboot":                                             "High",
		"svc power reboot":                                   "High",
		"am broadcast -a android.intent.action.MASTER_CLEAR": "High",
		"su -c id":                                           "High",
		"getprop | grep x":                                   "Low",
		"getprop; pm clear x":                                "High",
		"wm size":                                            "Low",
		"wm size 720x1280":                                   "Medium",
		"toybox ls /":                                        "Low",
		"#adb screencap":                                     "Low",
		"#adb pull /sdcard/a.txt":                            "Low",
		"#adb logcat -t 10":                                  "Low",
		"#adb push upload:" + sha + " /sdcard/a":             "Medium",
		"#adb push /etc/passwd /sdcard/a":                    "High",
		"#adb install upload:" + sha:                         "High",
		"#adb uninstall com.example.app":                     "High",
	}
	for command, want := range cases {
		if got := classifyADBRisk(command); got != want {
			t.Errorf("%q: risk %s, want %s", command, got, want)
		}
	}
	// SSH classification of the same strings is untouched.
	ssh := Connection{Type: "SSH"}
	if classifyRiskFor(ssh, "#adb screencap") != "High" || classifyRiskFor(ssh, "getprop") != "Medium" {
		t.Fatalf("ssh classification changed")
	}
	adb := Connection{Type: "ADB"}
	if commandUsesSudoFor(adb, "#adb screencap") || !commandUsesSudoFor(adb, "su -c id") || commandUsesSudoFor(adb, "getprop") {
		t.Fatalf("commandUsesSudoFor")
	}
}

func TestResolveADBBinary(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "adb")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if b := resolveADBBinary(exe); !b.Found || b.Source != "config" || b.Path != exe {
		t.Fatalf("configured: %+v", b)
	}
	// A configured path that is missing does not fall back.
	missing := filepath.Join(dir, "nope", "adb")
	if b := resolveADBBinary(missing); b.Found || b.Source != "config" || adbErrorKind(b.notFound()) != "adb_not_found" {
		t.Fatalf("missing configured: %+v", b)
	}

	oldLook, oldCand := adbLookPath, adbCandidates
	t.Cleanup(func() { adbLookPath, adbCandidates = oldLook, oldCand })
	adbLookPath = func(string) (string, error) { return "", errors.New("not on PATH") }
	adbCandidates = func() []adbCandidate {
		return []adbCandidate{{"homebrew", filepath.Join(dir, "missing-brew-adb")}, {"android-sdk", exe}}
	}
	b := resolveADBBinary("")
	if !b.Found || b.Source != "android-sdk" || b.Path != exe {
		t.Fatalf("fallback: %+v", b)
	}
	adbLookPath = func(string) (string, error) { return "/usr/bin/adb-on-path", nil }
	if b := resolveADBBinary(""); b.Source != "PATH" || b.Path != "/usr/bin/adb-on-path" {
		t.Fatalf("PATH first: %+v", b)
	}
	adbLookPath = func(string) (string, error) { return "", errors.New("no") }
	adbCandidates = func() []adbCandidate { return nil }
	b = resolveADBBinary("")
	if b.Found || !strings.Contains(b.notFound().Error(), "PATH") {
		t.Fatalf("not found: %+v %v", b, b.notFound())
	}
}

func TestADBCandidatesIncludeMacLocations(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	var paths []string
	for _, c := range adbCandidates() {
		paths = append(paths, c.path)
	}
	for _, want := range []string{"/opt/homebrew/bin/adb", "/usr/local/bin/adb"} {
		if !slices.Contains(paths, want) {
			t.Fatalf("%s missing from %v", want, paths)
		}
	}
}

func TestValidateADBConnection(t *testing.T) {
	ok := []Connection{{}, {AdbSerial: "20123B4567"}, {AdbTransport: "192.168.1.20:5555"}, {AdbTransport: "[fe80::1]:5555"}}
	for _, c := range ok {
		if err := validateADBConnection(c); err != nil {
			t.Fatalf("%+v: %v", c, err.message)
		}
	}
	bad := []Connection{{AdbSerial: "a b"}, {AdbSerial: "x\n"}, {AdbTransport: "host"}, {AdbTransport: "host:0"}, {AdbPath: "/x\x00y"}}
	for _, c := range bad {
		if err := validateADBConnection(c); err == nil {
			t.Fatalf("%+v accepted", c)
		}
	}
	if normalizeADBTransport(" tcp:10.0.0.5:5555 ") != "10.0.0.5:5555" {
		t.Fatal("tcp: prefix")
	}
}

// ---- app / storage ---------------------------------------------------------

// newADBTestApp is newTestApp without the seeded sample SSH connection.
func newADBTestApp(t *testing.T) *App {
	t.Helper()
	isolateEnv(t)
	t.Setenv("SSH_GATE_NO_SEED", "1")
	app := NewApp()
	t.Cleanup(func() { app.shutdown(context.Background()) })
	return app
}

func addADBConnection(t *testing.T, app *App, name, serial string, f *fakeADB) Connection {
	t.Helper()
	return addTestConnection(t, app, Connection{Name: name, Type: "ADB", AdbPath: f.path, AdbSerial: serial})
}

var (
	devTC52 = fakeDevice{Serial: "20123B4567", State: "device", Model: "TC52"}
	devFZN1 = fakeDevice{Serial: "FZN1A00123", State: "device", Model: "FZ_N1"}
)

func TestADBConnectionSaveAndReload(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	saved := addTestConnection(t, app, Connection{Name: "tc52", Type: "adb", AdbPath: f.path, AdbSerial: devTC52.Serial,
		Host: "leftover", User: "root", AuthMethod: "パスワード保管", Credential: "secret", SerialPort: "/dev/ttyUSB0"})
	if saved.Type != "ADB" || saved.Host != "" || saved.User != "" || saved.Credential != "" || saved.SerialPort != "" || saved.usesPassword() {
		t.Fatalf("adb row kept leftovers: %+v", saved)
	}
	conns, err := app.store.loadConnections()
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 1 || conns[0].Type != "ADB" || conns[0].AdbSerial != devTC52.Serial || conns[0].AdbPath != f.path {
		t.Fatalf("reloaded: %+v", conns)
	}
	if v := userVersion(t, app.store.path); v != 6 {
		t.Fatalf("user_version %d", v)
	}
	// Bad transport is refused with the field to mark.
	r := app.SaveConnection(Connection{Name: "bad", Type: "ADB", AdbTransport: "nohost"})
	if r.OK || r.Field != "adbTransport" {
		t.Fatalf("bad transport: %+v", r)
	}
	// Switching to SSH drops the adb fields.
	saved.Type, saved.Host, saved.User = "SSH", "example.com", "u"
	if r := app.SaveConnection(saved); !r.OK {
		t.Fatal(r.Message)
	}
	back, _ := app.connectionByID(saved.ID)
	if back.AdbPath != "" || back.AdbSerial != "" {
		t.Fatalf("ssh row kept adb fields: %+v", back)
	}
}

func TestADBTestConnectionAndListDevices(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52, devFZN1)
	conn := addADBConnection(t, app, "tc52", devTC52.Serial, f)
	r := app.TestConnection(conn.ID)
	if !r.OK || !strings.Contains(r.Message, "TC52") || !strings.Contains(r.Message, "config") {
		t.Fatalf("test: %+v", r)
	}
	unbound := addADBConnection(t, app, "any", "", f)
	if r := app.TestConnection(unbound.ID); r.OK || r.Code != "adb_device_ambiguous" {
		t.Fatalf("unbound with two devices: %+v", r)
	}
	list := app.ListADBDevices(f.path)
	if !list.OK || len(list.Devices) != 2 || list.Devices[1].Model != "FZ_N1" {
		t.Fatalf("list: %+v", list)
	}
	if r := app.StartTerminal("TERM-adb1", conn.ID, 80, 24); r.OK || r.Code != "adb_not_interactive" {
		t.Fatalf("terminal: %+v", r)
	}
}

// ---- MCP integration with the fake ----------------------------------------

func execADB(t *testing.T, app *App, host, command string) map[string]any {
	t.Helper()
	args, _ := json.Marshal(map[string]any{"host": host, "command": command, "agent_name": "claude"})
	out, isErr := callTool(t, app, "execute_command", string(args))
	if isErr {
		t.Fatalf("execute_command %q: %v", command, out)
	}
	return out
}

func approveOK(t *testing.T, app *App, id string) CommandRequest {
	t.Helper()
	if r := app.ApproveCommand(id, ""); !r.OK {
		t.Fatalf("approve %s: %+v", id, r)
	}
	req, _ := app.findRequest(id)
	return req
}

func TestADBListHosts(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	out, _ := callTool(t, app, "list_hosts", `{}`)
	hosts, _ := out["hosts"].([]any)
	if len(hosts) != 1 {
		t.Fatalf("hosts: %v", out)
	}
	h := hosts[0].(map[string]any)
	adb, _ := h["adb"].(map[string]any)
	if h["type"] != "adb" || h["executable"] != true || h["device_serial"] != devTC52.Serial || h["transport"] != "usb" ||
		adb["found"] != true || adb["source"] != "config" || adb["path"] != f.path {
		t.Fatalf("adb host: %v", h)
	}
	if _, leaked := h["host"]; leaked {
		t.Fatalf("host leaked: %v", h)
	}
}

func TestADBExecuteCommandThroughApproval(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)

	out := execADB(t, app, "tc52", "getprop ro.product.model")
	if out["state"] != statePending || out["risk"] != "Low" || out["requires_approval"] != true {
		t.Fatalf("queued: %v", out)
	}
	if len(f.deviceCalls()) != 0 {
		t.Fatalf("ran before approval: %v", f.calls())
	}
	id := out["request_id"].(string)
	req := approveOK(t, app, id)
	if req.Status != stateSucceeded || strings.TrimSpace(req.Stdout) != "TC52" || req.ExitCode == nil || *req.ExitCode != 0 {
		t.Fatalf("result: %+v", req)
	}
	want := []string{"-s", devTC52.Serial, "shell", "getprop ro.product.model"}
	if calls := f.deviceCalls(); len(calls) != 1 || !slices.Equal(calls[0], want) {
		t.Fatalf("adb calls: %v", calls)
	}
	if req.TargetFP != "adb:"+devTC52.Serial {
		t.Fatalf("target fp %q", req.TargetFP)
	}

	// A non-zero exit is the command's result.
	id = execADB(t, app, "tc52", "exit 3")["request_id"].(string)
	req = approveOK(t, app, id)
	if req.Status != stateFailed || req.ErrorKind != "exit_nonzero" || req.ExitCode == nil || *req.ExitCode != 3 {
		t.Fatalf("exit 3: %+v", req)
	}

	// High risk shell commands are High.
	if out := execADB(t, app, "tc52", "pm uninstall com.example"); out["risk"] != "High" {
		t.Fatalf("pm uninstall: %v", out)
	}
	// The approval screen resolves the adb target without host keys.
	target := app.GetApprovalTarget(id)
	if !target.Found || !target.Executable || target.Type != "ADB" || target.CurrentFP != "adb:"+devTC52.Serial {
		t.Fatalf("approval target: %+v", target)
	}
	// get_request_status shows the outcome.
	status, _ := callTool(t, app, "get_request_status", `{"request_ids":["`+id+`"]}`)
	entry := status["requests"].([]any)[0].(map[string]any)
	if entry["error_kind"] != "exit_nonzero" {
		t.Fatalf("status: %v", entry)
	}
}

// Two devices on one PC (e.g. a Zebra TC52 and a Panasonic FZ-N1): each
// connection reaches only its own device, and an unbound connection is
// refused instead of letting adb pick one.
func TestADBTwoDevicesBoundBySerial(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52, devFZN1)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	addADBConnection(t, app, "fzn1", devFZN1.Serial, f)
	addADBConnection(t, app, "unbound", "", f)

	for host, dev := range map[string]fakeDevice{"tc52": devTC52, "fzn1": devFZN1} {
		id := execADB(t, app, host, "getprop ro.product.model")["request_id"].(string)
		req := approveOK(t, app, id)
		if strings.TrimSpace(req.Stdout) != dev.Model {
			t.Fatalf("%s reached %q", host, req.Stdout)
		}
	}
	for _, c := range f.deviceCalls() {
		if c[1] != devTC52.Serial && c[1] != devFZN1.Serial {
			t.Fatalf("call without a bound serial: %v", c)
		}
	}
	before := len(f.deviceCalls())
	id := execADB(t, app, "unbound", "getprop ro.product.model")["request_id"].(string)
	r := app.ApproveCommand(id, "")
	req, _ := app.findRequest(id)
	if r.OK || req.Status != stateFailed || req.ErrorKind != "adb_device_ambiguous" ||
		!strings.Contains(req.Stderr, devTC52.Serial) || !strings.Contains(req.Stderr, "FZ_N1") {
		t.Fatalf("ambiguous: %+v %+v", r, req)
	}
	if len(f.deviceCalls()) != before {
		t.Fatalf("an unbound run reached a device: %v", f.deviceCalls()[before:])
	}
	// The agent sees a fixed message, not the local detail.
	status, _ := callTool(t, app, "get_request_status", `{"request_ids":["`+id+`"]}`)
	entry := status["requests"].([]any)[0].(map[string]any)
	if stderr, _ := entry["stderr"].(string); !strings.Contains(stderr, "adbSerial") || strings.Contains(stderr, f.path) {
		t.Fatalf("agent stderr: %q", stderr)
	}

	// adb_devices lists both with their bound connection names.
	out, isErr := callTool(t, app, "adb_devices", `{"host":"tc52"}`)
	if isErr {
		t.Fatalf("adb_devices: %v", out)
	}
	devices := out["devices"].([]any)
	if len(devices) != 2 {
		t.Fatalf("devices: %v", out)
	}
	first := devices[0].(map[string]any)
	if first["serial"] != devTC52.Serial || first["model"] != "TC52" || !slices.Contains(anyStrings(first["bound_hosts"]), "tc52") {
		t.Fatalf("first device: %v", first)
	}
}

func anyStrings(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func TestADBDeviceStates(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, fakeDevice{Serial: "UNAUTH1", State: "unauthorized"})
	addADBConnection(t, app, "a", "UNAUTH1", f)
	addADBConnection(t, app, "missing", "NOPE", f)
	addTestConnection(t, app, Connection{Name: "noadb", Type: "ADB", AdbPath: filepath.Join(t.TempDir(), "adb"), AdbSerial: "X"})
	for host, kind := range map[string]string{"a": "adb_unauthorized", "missing": "adb_device_not_found", "noadb": "adb_not_found"} {
		id := execADB(t, app, host, "getprop")["request_id"].(string)
		app.ApproveCommand(id, "")
		req, _ := app.findRequest(id)
		if req.Status != stateFailed || req.ErrorKind != kind {
			t.Fatalf("%s: %+v", host, req)
		}
	}
}

func TestADBTargetChangedRefusesApproval(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52, devFZN1)
	conn := addADBConnection(t, app, "dev", devTC52.Serial, f)
	id := execADB(t, app, "dev", "getprop")["request_id"].(string)
	conn.AdbSerial = devFZN1.Serial
	if r := app.SaveConnection(conn); !r.OK {
		t.Fatal(r.Message)
	}
	if r := app.ApproveCommand(id, ""); r.OK || r.Code != "target_changed" {
		t.Fatalf("approve after re-binding: %+v", r)
	}
	if len(f.deviceCalls()) != 0 {
		t.Fatalf("ran: %v", f.calls())
	}
}

func TestADBWirelessTransportConnects(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	st := f.state()
	st.Connectable = []string{"192.168.1.20:5555"}
	f.setState(st)
	addTestConnection(t, app, Connection{Name: "wifi", Type: "ADB", AdbPath: f.path, AdbTransport: "tcp:192.168.1.20:5555"})
	id := execADB(t, app, "wifi", "echo hi")["request_id"].(string)
	req := approveOK(t, app, id)
	if req.Status != stateSucceeded {
		t.Fatalf("wifi: %+v", req)
	}
	calls := f.calls()
	if !slices.ContainsFunc(calls, func(c []string) bool { return len(c) == 2 && c[0] == "connect" && c[1] == "192.168.1.20:5555" }) {
		t.Fatalf("no adb connect: %v", calls)
	}
	if last := f.deviceCalls(); last[len(last)-1][1] != "192.168.1.20:5555" {
		t.Fatalf("serial: %v", last)
	}
}

func TestADBScreencapAndFetchArtifact(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	out, isErr := callTool(t, app, "adb_screencap", `{"host":"tc52","agent_name":"claude","reason":"見る"}`)
	if isErr || out["state"] != statePending || out["requested_command"] != "#adb screencap" || out["risk"] != "Low" {
		t.Fatalf("screencap: %v", out)
	}
	id := out["request_id"].(string)
	// Not finished yet.
	if out, isErr := callTool(t, app, "adb_fetch_artifact", `{"request_id":"`+id+`"}`); !isErr || out["error_kind"] != "not_finished" {
		t.Fatalf("early fetch: %v", out)
	}
	req := approveOK(t, app, id)
	if req.Status != stateSucceeded || !strings.Contains(req.Stdout, "screencap.png") {
		t.Fatalf("screencap run: %+v", req)
	}
	want := []string{"-s", devTC52.Serial, "exec-out", "screencap", "-p"}
	if calls := f.deviceCalls(); !slices.Equal(calls[len(calls)-1], want) {
		t.Fatalf("calls: %v", calls)
	}
	// Raw response: an image block plus base64 in structuredContent.
	rec := app.serveTest(t, mcpCall{body: toolCall("adb_fetch_artifact", `{"request_id":"`+id+`"}`)})
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	var resp struct {
		Result struct {
			Content           []map[string]any `json:"content"`
			StructuredContent map[string]any   `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	art := resp.Result.StructuredContent["artifact"].(map[string]any)
	data, err := base64.StdEncoding.DecodeString(art["content_base64"].(string))
	if err != nil || string(data) != string(fakePNG(64)) || art["mime_type"] != "image/png" {
		t.Fatalf("artifact: %v %v", art, err)
	}
	if len(resp.Result.Content) != 2 || resp.Result.Content[1]["type"] != "image" || strings.Contains(resp.Result.Content[0]["text"].(string), "content_base64") {
		t.Fatalf("content blocks: %v", resp.Result.Content)
	}
	// Another agent's token cannot read it.
	enableBearer(t, app)
	other := issueAgentToken(t, app, "other")
	if out, isErr := callToolAuth(t, app, other, "adb_fetch_artifact", `{"request_id":"`+id+`"}`); !isErr || out["error_kind"] != "not_found" {
		t.Fatalf("foreign fetch: %v", out)
	}
}

func TestADBScreencapNotPNG(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	st := f.state()
	st.ScreencapNotPNG = true
	f.setState(st)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	out, _ := callTool(t, app, "adb_screencap", `{"host":"tc52","agent_name":"claude"}`)
	id := out["request_id"].(string)
	app.ApproveCommand(id, "")
	req, _ := app.findRequest(id)
	if req.Status != stateFailed || req.ErrorKind != "adb_bad_output" {
		t.Fatalf("not png: %+v", req)
	}
}

func TestADBPullPushInstallUninstallLogcat(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	f.putFile(devTC52.Serial, "/sdcard/report.txt", []byte("hello from device"))
	f.putFile(devTC52.Serial, "/sdcard/dir/inner.txt", []byte("x"))

	// pull
	out, _ := callTool(t, app, "adb_pull", `{"host":"tc52","agent_name":"claude","remote_path":"/sdcard/report.txt"}`)
	if out["risk"] != "Low" || out["requested_command"] != "#adb pull /sdcard/report.txt" {
		t.Fatalf("pull queued: %v", out)
	}
	id := out["request_id"].(string)
	approveOK(t, app, id)
	fetched, isErr := callTool(t, app, "adb_fetch_artifact", `{"request_id":"`+id+`"}`)
	if isErr {
		t.Fatalf("fetch: %v", fetched)
	}
	art := fetched["artifact"].(map[string]any)
	if data, _ := base64.StdEncoding.DecodeString(art["content_base64"].(string)); string(data) != "hello from device" || art["name"] != "report.txt" {
		t.Fatalf("pulled: %v", art)
	}
	// A directory is refused before anything is copied.
	out, _ = callTool(t, app, "adb_pull", `{"host":"tc52","agent_name":"claude","remote_path":"/sdcard/dir"}`)
	id = out["request_id"].(string)
	app.ApproveCommand(id, "")
	if req, _ := app.findRequest(id); req.ErrorKind != "adb_invalid" {
		t.Fatalf("pull dir: %+v", req)
	}
	// A missing file is the device's answer (exit_nonzero).
	out, _ = callTool(t, app, "adb_pull", `{"host":"tc52","agent_name":"claude","remote_path":"/sdcard/none.txt"}`)
	id = out["request_id"].(string)
	app.ApproveCommand(id, "")
	if req, _ := app.findRequest(id); req.ErrorKind != "exit_nonzero" || !strings.Contains(req.Stderr, "No such file") {
		t.Fatalf("pull missing: %+v", req)
	}

	// push with uploaded bytes: Medium, staged under its SHA-256.
	payload := base64.StdEncoding.EncodeToString([]byte("config=1\n"))
	out, _ = callTool(t, app, "adb_push", `{"host":"tc52","agent_name":"claude","content_base64":"`+payload+`","remote_path":"/sdcard/Download/app.conf"}`)
	if out["risk"] != "Medium" || !strings.HasPrefix(out["requested_command"].(string), "#adb push upload:") {
		t.Fatalf("push queued: %v", out)
	}
	approveOK(t, app, out["request_id"].(string))
	if data, err := f.readFile(devTC52.Serial, "/sdcard/Download/app.conf"); err != nil || string(data) != "config=1\n" {
		t.Fatalf("pushed: %q %v", data, err)
	}
	// push from a gate PC path: High.
	local := filepath.Join(t.TempDir(), "local.bin")
	_ = os.WriteFile(local, []byte("local"), 0o600)
	args, _ := json.Marshal(map[string]any{"host": "tc52", "agent_name": "claude", "local_path": local, "remote_path": "/sdcard/l.bin"})
	out, _ = callTool(t, app, "adb_push", string(args))
	if out["risk"] != "High" {
		t.Fatalf("local push risk: %v", out)
	}

	// install from uploaded bytes, then uninstall.
	apk := base64.StdEncoding.EncodeToString([]byte("APK:com.example.scanner"))
	out, _ = callTool(t, app, "adb_install", `{"host":"tc52","agent_name":"claude","apk_base64":"`+apk+`","reinstall":true,"grant_permissions":true}`)
	cmd := out["requested_command"].(string)
	if out["risk"] != "High" || !strings.HasPrefix(cmd, "#adb install -r -g upload:") {
		t.Fatalf("install queued: %v", out)
	}
	req := approveOK(t, app, out["request_id"].(string))
	if req.Status != stateSucceeded || !strings.Contains(req.Stdout, "Success") || !slices.Contains(f.installed(devTC52.Serial), "com.example.scanner") {
		t.Fatalf("install: %+v %v", req, f.installed(devTC52.Serial))
	}
	last := f.deviceCalls()[len(f.deviceCalls())-1]
	if last[2] != "install" || last[3] != "-r" || last[4] != "-g" || !strings.HasSuffix(last[5], ".apk") {
		t.Fatalf("install call: %v", last)
	}
	// a failing install is exit_nonzero with adb's message.
	bad := base64.StdEncoding.EncodeToString([]byte("BAD"))
	out, _ = callTool(t, app, "adb_install", `{"host":"tc52","agent_name":"claude","apk_base64":"`+bad+`"}`)
	id = out["request_id"].(string)
	app.ApproveCommand(id, "")
	if req, _ := app.findRequest(id); req.ErrorKind != "exit_nonzero" || !strings.Contains(req.Stderr, "INSTALL_FAILED_INVALID_APK") {
		t.Fatalf("bad install: %+v", req)
	}
	// install from a local .apk path.
	localAPK := filepath.Join(t.TempDir(), "tool.apk")
	_ = os.WriteFile(localAPK, []byte("APK:com.example.tool"), 0o600)
	args, _ = json.Marshal(map[string]any{"host": "tc52", "agent_name": "claude", "apk_path": localAPK})
	out, _ = callTool(t, app, "adb_install", string(args))
	approveOK(t, app, out["request_id"].(string))
	if !slices.Contains(f.installed(devTC52.Serial), "com.example.tool") {
		t.Fatalf("local install: %v", f.installed(devTC52.Serial))
	}

	out, _ = callTool(t, app, "adb_uninstall", `{"host":"tc52","agent_name":"claude","package":"com.example.scanner"}`)
	if out["risk"] != "High" || out["requested_command"] != "#adb uninstall com.example.scanner" {
		t.Fatalf("uninstall queued: %v", out)
	}
	approveOK(t, app, out["request_id"].(string))
	if slices.Contains(f.installed(devTC52.Serial), "com.example.scanner") {
		t.Fatalf("still installed")
	}

	// logcat
	out, _ = callTool(t, app, "adb_logcat", `{"host":"tc52","agent_name":"claude","lines":2,"filter":["*:W"]}`)
	if out["requested_command"] != "#adb logcat -t 2 *:W" || out["risk"] != "Low" {
		t.Fatalf("logcat queued: %v", out)
	}
	req = approveOK(t, app, out["request_id"].(string))
	if strings.Contains(req.Stdout, "first") || !strings.Contains(req.Stdout, "third") {
		t.Fatalf("logcat: %q", req.Stdout)
	}
	last = f.deviceCalls()[len(f.deviceCalls())-1]
	if !slices.Equal(last, []string{"-s", devTC52.Serial, "logcat", "-d", "-t", "2", "*:W"}) {
		t.Fatalf("logcat call: %v", last)
	}
}

func TestADBToolInputErrors(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	addTestConnection(t, app, Connection{Name: "ssh1", Host: "example.com", User: "u"})
	if out, isErr := callTool(t, app, "adb_screencap", `{"host":"ssh1","agent_name":"claude"}`); !isErr || out["error_kind"] != "not_adb_host" {
		t.Fatalf("ssh host: %v", out)
	}
	for _, args := range []string{
		`{"host":"tc52","agent_name":"claude"}`,                                         // install without source
		`{"host":"tc52","agent_name":"claude","apk_path":"/a.apk","apk_base64":"QQ=="}`, // both
		`{"host":"tc52","agent_name":"claude","apk_base64":"***"}`,                      // bad base64
		`{"host":"tc52","agent_name":"claude","apk_path":"relative.apk"}`,               // relative
	} {
		rec := app.serveTest(t, mcpCall{body: toolCall("adb_install", args)})
		if !strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("%s accepted: %s", args, rec.Body.String())
		}
	}
	rec := app.serveTest(t, mcpCall{body: toolCall("adb_uninstall", `{"host":"tc52","agent_name":"claude","package":"x; rm -rf /"}`)})
	if !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("bad package accepted: %s", rec.Body.String())
	}
	if len(f.deviceCalls()) != 0 {
		t.Fatalf("ran: %v", f.calls())
	}
}

// An agent with an approval bypass gets a Low adb result at once, with the
// screenshot inline; High stays queued.
func TestADBBypassScreencapInline(t *testing.T) {
	app := newADBTestApp(t)
	enableBearer(t, app)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	app.setAgentApprovalBypass("trusted", true)
	token := issueAgentToken(t, app, "trusted")

	rec := app.serveTest(t, mcpCall{auth: "Bearer " + token, body: toolCall("adb_screencap", `{"host":"tc52"}`)})
	var resp struct {
		Result struct {
			Content           []map[string]any `json:"content"`
			StructuredContent map[string]any   `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	sc := resp.Result.StructuredContent
	if sc["state"] != stateAutoSucceeded || sc["auto_executed"] != true {
		t.Fatalf("bypass: %v", sc)
	}
	art, _ := sc["artifact"].(map[string]any)
	if art == nil || art["content_base64"] == nil || len(resp.Result.Content) != 2 {
		t.Fatalf("inline artifact: %v", sc)
	}
	out, _ := callToolAuth(t, app, token, "adb_uninstall", `{"host":"tc52","package":"com.example.app"}`)
	if out["state"] != statePending {
		t.Fatalf("High bypassed: %v", out)
	}
	out, _ = callToolAuth(t, app, token, "execute_command", `{"host":"tc52","command":"getprop ro.product.model"}`)
	if out["state"] != stateAutoSucceeded || !strings.Contains(out["stdout"].(string), "TC52") {
		t.Fatalf("bypass shell: %v", out)
	}
}

func TestADBNoAISession(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	conn := addADBConnection(t, app, "tc52", devTC52.Serial, f)
	_, _, err := app.aiMgr().open(context.Background(), aiOpenRequest{Owner: "claude", Conn: conn})
	if err == nil || !strings.Contains(err.Error(), "adb") {
		t.Fatalf("ai session on adb: %v", err)
	}
}

func TestADBToolsListed(t *testing.T) {
	names := map[string]bool{}
	for _, tool := range mcpTools() {
		names[tool["name"].(string)] = true
	}
	for _, n := range []string{"adb_devices", "adb_install", "adb_uninstall", "adb_push", "adb_pull", "adb_screencap", "adb_logcat", "adb_fetch_artifact", "execute_command"} {
		if !names[n] {
			t.Fatalf("%s not listed", n)
		}
	}
}

func TestADBConfigFileEntries(t *testing.T) {
	typ := "adb"
	serial := "20123B4567"
	host := "x"
	cc := ConnectionConfig{Name: "tc52", Type: &typ, AdbSerial: &serial}
	if errs := cc.validate(); len(errs) != 0 {
		t.Fatalf("valid adb entry: %v", errs)
	}
	conn := normalizeConnection(cc.toConnection())
	if conn.Type != "ADB" || conn.AdbSerial != serial {
		t.Fatalf("toConnection: %+v", conn)
	}
	cc.Host = &host
	if errs := cc.validate(); len(errs) == 0 {
		t.Fatalf("host on adb accepted")
	}
	ssh := ConnectionConfig{Name: "s", Host: &host, User: &host, AdbSerial: &serial}
	if errs := ssh.validate(); len(errs) == 0 || !strings.Contains(strings.Join(errs, ","), "adbSerial") {
		t.Fatalf("adbSerial on ssh: %v", errs)
	}
}

func TestADBTimeout(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	out, _ := callTool(t, app, "execute_command", `{"host":"tc52","command":"sleep 5","agent_name":"claude","timeout_seconds":1}`)
	id := out["request_id"].(string)
	app.ApproveCommand(id, "")
	req, _ := app.findRequest(id)
	if req.Status != stateFailed || req.ErrorKind != "timeout" {
		t.Fatalf("timeout: %+v", req)
	}
}
