package main

// Tests for the feat/adb x v1.04 UX (u01-u10) merge (phase9-ux.md
// "integrate（adb の接続先との組み合わせ）").

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// tableColumns lists a table's columns in a database file.
func tableColumns(t *testing.T, path, table string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY name`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}

func tableNames(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	return out
}

// TestMigrateV103DatabaseToV6: testdata/v1.03.sqlite was written by the
// v1.03 release code (main c102a0f, headless, two connections from a config
// file and two pending execute_command requests). Opening it migrates it in
// one step v5 -> v6: a .bak-v5 copy is kept, the adb columns and every
// v1.04 UX table / column appear, the schema equals a fresh v6 database, and
// the old rows load with empty defaults and keep working.
func TestMigrateV103DatabaseToV6(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("testdata", "v1.03.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	isolateEnv(t)
	t.Setenv("SSH_GATE_NO_SEED", "1")
	dbPath := defaultDatabasePath()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, src, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, dbPath); v != 5 {
		t.Fatalf("fixture user_version %d, want 5 (v1.03)", v)
	}
	if slices.Contains(tableColumns(t, dbPath, "connections"), "adb_serial") || tableExists(t, dbPath, "conn_auto_approvals") {
		t.Fatal("fixture already has v1.04 columns")
	}

	app := NewApp()
	t.Cleanup(func() { app.shutdown(context.Background()) })
	if app.store == nil {
		t.Fatal("store did not open")
	}
	if v := userVersion(t, dbPath); v != schemaVersion || schemaVersion != 6 {
		t.Fatalf("user_version %d (schemaVersion %d), want 6", v, schemaVersion)
	}
	backup := dbPath + ".bak-v5"
	if !fileExists(backup) || userVersion(t, backup) != 5 || tableExists(t, backup, "conn_auto_approvals") {
		t.Fatalf("no faithful v5 backup at %s", backup)
	}

	// The migrated schema is exactly what a fresh v6 database has.
	freshDir := t.TempDir()
	fresh, err := openStore(filepath.Join(freshDir, "fresh.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	freshPath := fresh.path
	fresh.Close()
	// (The fixture also has the headless-only admin_audit / config_applied.)
	gotTables, wantTables := tableNames(t, dbPath), tableNames(t, freshPath)
	for _, table := range wantTables {
		if !slices.Contains(gotTables, table) {
			t.Fatalf("table %s missing after migration\n got %v\nwant %v", table, gotTables, wantTables)
		}
	}
	for _, table := range wantTables {
		if got, want := tableColumns(t, dbPath, table), tableColumns(t, freshPath, table); !slices.Equal(got, want) {
			t.Fatalf("%s columns\n got %v\nwant %v", table, got, want)
		}
	}
	for _, col := range []string{"work_dir", "path_prepend_json", "env_json", "adb_path", "adb_serial", "adb_transport"} {
		if !slices.Contains(tableColumns(t, dbPath, "connections"), col) {
			t.Fatalf("connections.%s missing", col)
		}
	}
	for _, col := range []string{"transfer_json", "redact_json", "resubmitted_from", "title", "purpose"} {
		if !slices.Contains(tableColumns(t, dbPath, "command_requests"), col) {
			t.Fatalf("command_requests.%s missing", col)
		}
	}

	// Old rows: SSH and serial connections with empty v1.04 / adb fields.
	conns := app.GetInitialData().Connections
	byName := map[string]Connection{}
	for _, c := range conns {
		byName[c.Name] = c
	}
	ssh, serial := byName["legacy-ssh"], byName["legacy-serial"]
	if ssh.Type != "SSH" || ssh.Host != "192.0.2.10" || ssh.WorkDir != "" || len(ssh.PathPrepend) != 0 || len(ssh.Env) != 0 || ssh.AdbSerial != "" {
		t.Fatalf("legacy ssh row: %+v", ssh)
	}
	if serial.Type != "Serial" || serial.SerialPort != "/dev/ttyUSB9" || serial.AdbPath != "" {
		t.Fatalf("legacy serial row: %+v", serial)
	}
	// Old pending requests load with empty labels and stay approvable data.
	var legacy []CommandRequest
	app.mu.RLock()
	for _, r := range app.requests {
		if r.Reason == "v103 fixture" {
			legacy = append(legacy, r)
		}
	}
	app.mu.RUnlock()
	if len(legacy) != 2 {
		t.Fatalf("legacy requests: %+v", legacy)
	}
	for _, r := range legacy {
		if r.Status != statePending || r.Title != "" || r.Transfer != nil || r.ResubmittedFrom != "" || r.TargetFP != "ops@192.0.2.10:22" {
			t.Fatalf("legacy request: %+v", r)
		}
	}
	// The u10 fields and an adb connection can be written to the old file.
	ssh.WorkDir = "/srv/app"
	if r := app.SaveConnection(ssh); !r.OK {
		t.Fatalf("save legacy ssh with workDir: %+v", r)
	}
	if r := app.SaveConnection(Connection{Name: "tc52", Type: "ADB", AdbSerial: "20123B4567"}); !r.OK {
		t.Fatalf("add adb to migrated db: %+v", r)
	}
	reloaded, err := app.store.loadConnections()
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, c := range reloaded {
		if (c.Name == "legacy-ssh" && c.WorkDir == "/srv/app") || (c.Name == "tc52" && c.Type == "ADB" && c.AdbSerial == "20123B4567") {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("reloaded: %+v", reloaded)
	}

	// A second open is a no-op: no new backup, still v6.
	app.shutdown(context.Background())
	again, err := openStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.prevVersion != 6 || fileExists(dbPath+".bak-v6") {
		t.Fatalf("reopen: prev %d", again.prevVersion)
	}
}

// TestNewerDatabaseStillRefused: a build refuses a database from a newer
// schema as before. v1.03 (schemaVersion 5) does the same to a v6 file
// (checked by hand with the real v1.03 binary, see the merge commit).
func TestNewerDatabaseStillRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh-gate.sqlite")
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	store.Close()
	if _, err := openStore(path); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("v%d", schemaVersion+1)) {
		t.Fatalf("newer database opened: %v", err)
	}
}

// TestADBConnAutoApprovalRules (u03 x adb): a grant made from an adb shell
// command covers Low / Medium adb shell commands on that device, judged by
// the Android rules; High adb operations and install / push never pass, and
// no grant can be made from an install / push request.
func TestADBConnAutoApprovalRules(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	app.mu.Lock()
	app.mcp.RequireApprovalWriteOp = false
	app.mu.Unlock()

	// Grant from a Medium Android command (input tap).
	out := execADB(t, app, "tc52", "input tap 10 10")
	if out["risk"] != "Medium" {
		t.Fatalf("input tap risk: %v", out)
	}
	reasons, _ := out["risk_reasons"].([]any)
	if len(reasons) == 0 || !strings.Contains(fmt.Sprint(reasons), "Android の input") {
		t.Fatalf("risk_reasons not from the adb rules: %v", out)
	}
	if r := app.ApproveCommandWithAutoApproval(out["request_id"].(string), "", 8); !r.OK {
		t.Fatalf("grant from adb shell: %+v", r)
	}
	// Low shell command: auto-passes on the device.
	out = execADB(t, app, "tc52", "getprop ro.product.model")
	if out["state"] != stateAutoSucceeded || !strings.HasPrefix(fmt.Sprint(out["decided_by"]), decidedByAutoPrefix) {
		t.Fatalf("Low adb shell under a grant: %v", out)
	}
	// High by the Android rules (pm uninstall): waits.
	out = execADB(t, app, "tc52", "pm uninstall com.example.app")
	if out["risk"] != "High" || out["state"] != statePending {
		t.Fatalf("High adb shell auto-passed: %v", out)
	}
	// High directives (uninstall) and push (Medium, a transfer) wait.
	out, _ = callTool(t, app, "adb_uninstall", `{"host":"tc52","agent_name":"claude","package":"com.example.app"}`)
	if out["state"] != statePending {
		t.Fatalf("adb_uninstall auto-passed: %v", out)
	}
	payload := base64.StdEncoding.EncodeToString([]byte("x=1\n"))
	out, _ = callTool(t, app, "adb_push", `{"host":"tc52","agent_name":"claude","content_base64":"`+payload+`","remote_path":"/sdcard/a.conf"}`)
	if out["risk"] != "Medium" || out["state"] != statePending {
		t.Fatalf("adb_push under a Medium grant: %v", out)
	}
	pushID := out["request_id"].(string)
	// Read-only directives (Low) pass.
	out, _ = callTool(t, app, "adb_logcat", `{"host":"tc52","agent_name":"claude","lines":5}`)
	if out["state"] != stateAutoSucceeded {
		t.Fatalf("adb_logcat under a grant: %v", out)
	}
	// No grant from a push request.
	if r := app.ApproveCommandWithAutoApproval(pushID, "", 8); r.OK || r.Code != "auto_unsupported" || !r.Pending {
		t.Fatalf("grant from adb_push: %+v", r)
	}
	if n := len(app.ListConnAutoApprovals()); n != 1 {
		t.Fatalf("grants: %d", n)
	}
	// The fake device never saw the uninstall or the push.
	for _, call := range f.deviceCalls() {
		if slices.Contains(call, "uninstall") || slices.Contains(call, "push") {
			t.Fatalf("ran without approval: %v", call)
		}
	}
}

// TestFileTransferRefusesADBHost (u04 x adb): put_file / get_file are SFTP
// only; an adb connection answers adb_not_supported and queues nothing.
func TestFileTransferRefusesADBHost(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	for tool, args := range map[string]string{
		"put_file": `{"host":"tc52","path":"/sdcard/a.txt","content":"x","agent_name":"claude"}`,
		"get_file": `{"host":"tc52","path":"/sdcard/a.txt","agent_name":"claude"}`,
	} {
		out, isErr := callTool(t, app, tool, args)
		if !isErr || out["error_kind"] != "adb_not_supported" || !strings.Contains(fmt.Sprint(out["message"]), "adb_push") {
			t.Fatalf("%s on adb: %v", tool, out)
		}
	}
	app.mu.RLock()
	n := len(app.requests)
	app.mu.RUnlock()
	if n != 0 {
		t.Fatalf("queued %d requests", n)
	}
}

// TestADBResubmitRules (u05 x adb): adb shell commands and path / read-only
// directives can be resubmitted and are re-classified with the Android
// rules; install / push with sent bytes cannot (the bytes are kept 24 h),
// and their approval wait is capped at that.
func TestADBResubmitRules(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)

	shell, _ := callTool(t, app, "execute_command", `{"host":"tc52","command":"pm uninstall com.x.y","agent_name":"claude","approval_ttl":"1h","title":"消す"}`)
	pull, _ := callTool(t, app, "adb_pull", `{"host":"tc52","agent_name":"claude","remote_path":"/sdcard/r.txt","approval_ttl":"1h"}`)
	payload := base64.StdEncoding.EncodeToString([]byte("apk-bytes"))
	push, _ := callTool(t, app, "adb_push", `{"host":"tc52","agent_name":"claude","content_base64":"`+payload+`","remote_path":"/sdcard/a.bin","approval_ttl":"7d"}`)
	if got := ttlOf(t, push); got != adbFileTTL || !strings.Contains(fmt.Sprint(push["notice"]), "24h") {
		t.Fatalf("upload push ttl %s, notice %v", got, push["notice"])
	}
	if got := ttlOf(t, pull); got != time.Hour {
		t.Fatalf("pull ttl %s", got)
	}
	expireByClock(app, 48*time.Hour)

	res, isErr := callTool(t, app, "resubmit_request", `{"request_id":"`+shell["request_id"].(string)+`","agent_name":"claude"}`)
	if isErr || res["state"] != statePending || res["risk"] != "High" {
		t.Fatalf("resubmit adb shell (must stay High by the Android rules): %v", res)
	}
	copyReq, _ := app.findRequest(res["request_id"].(string))
	if copyReq.Risk != "High" || copyReq.Title != "消す" || copyReq.TargetFP != "adb:"+devTC52.Serial {
		t.Fatalf("resubmitted copy: %+v", copyReq)
	}
	res, isErr = callTool(t, app, "resubmit_request", `{"request_id":"`+pull["request_id"].(string)+`","agent_name":"claude"}`)
	if isErr || res["state"] != statePending || res["risk"] != "Low" || res["requested_command"] != "#adb pull /sdcard/r.txt" {
		t.Fatalf("resubmit adb_pull: %v", res)
	}
	res, isErr = callTool(t, app, "resubmit_request", `{"request_id":"`+push["request_id"].(string)+`","agent_name":"claude"}`)
	if !isErr || res["error_kind"] != "not_resubmittable" || !strings.Contains(fmt.Sprint(res["message"]), "adb_push") {
		t.Fatalf("resubmit upload push: %v", res)
	}
}

// TestADBExitCodeOutcome (u06 x adb): a non-zero adb shell exit is
// outcome=completed with the exit code and no isError on a direct run; an
// unreachable device is gate_failed.
func TestADBExitCodeOutcome(t *testing.T) {
	app := newADBTestApp(t)
	enableBearer(t, app)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	missing := addADBConnection(t, app, "gone", "NOSUCHDEVICE", f)
	_ = missing
	app.setAgentApprovalBypass("trusted", true)
	token := issueAgentToken(t, app, "trusted")

	out, isErr := callToolAuth(t, app, token, "execute_command", `{"host":"tc52","command":"exit 3"}`)
	if isErr || out["outcome"] != outcomeCompleted || fmt.Sprint(out["exit_code"]) != "3" || out["error_kind"] != "exit_nonzero" {
		t.Fatalf("adb exit 3: isErr=%v %v", isErr, out)
	}
	out, isErr = callToolAuth(t, app, token, "execute_command", `{"host":"gone","command":"getprop ro.product.model"}`)
	if !isErr || out["outcome"] != outcomeGateFailed {
		t.Fatalf("missing device: isErr=%v %v", isErr, out)
	}
}

// TestADBToolsTitlePurposeAgentName (u07, u08 x adb): adb_* tools take
// title / purpose and approval_ttl like execute_command; with an agent
// token a different agent_name is replaced by the token's name with a
// warning and the request is queued (no bypass).
func TestADBToolsTitlePurposeAgentName(t *testing.T) {
	app := newADBTestApp(t)
	enableBearer(t, app)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	app.setAgentApprovalBypass("trusted", true)
	token := issueAgentToken(t, app, "trusted")

	out, isErr := callToolAuth(t, app, token, "adb_screencap", `{"host":"tc52","title":"画面確認","purpose":"表示崩れの調査","agent_name":"claude-code"}`)
	if isErr || out["state"] != statePending || out["requested_by"] != "trusted" || out["title"] != "画面確認" || out["purpose"] != "表示崩れの調査" {
		t.Fatalf("adb_screencap with a mismatched name: %v", out)
	}
	if w, _ := out["warning"].(string); !strings.Contains(w, `"trusted"`) || !strings.Contains(w, "no approval bypass") {
		t.Fatalf("warning: %v", out)
	}
	// Same tool with the right name is bypassed (Low) and keeps the labels.
	out, isErr = callToolAuth(t, app, token, "adb_logcat", `{"host":"tc52","title":"ログ","lines":3}`)
	if isErr || out["state"] != stateAutoSucceeded || out["title"] != "ログ" {
		t.Fatalf("adb_logcat bypass with title: %v", out)
	}
	// Every queued adb_* tool advertises title / purpose / approval_ttl.
	for _, tool := range adbTools() {
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		name := tool["name"].(string)
		if name == "adb_devices" || name == "adb_fetch_artifact" {
			continue
		}
		for _, key := range []string{"title", "purpose", "approval_ttl", "agent_name"} {
			if props[key] == nil {
				t.Fatalf("%s has no %s", name, key)
			}
		}
	}
}

// TestADBFetchArtifactByPrefix (u09 x adb): adb_fetch_artifact resolves a
// request_id prefix like get_request_status, and the same client_request_id
// with a different adb operation is an idempotency_conflict.
func TestADBFetchArtifactByPrefix(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	addADBConnection(t, app, "tc52", devTC52.Serial, f)
	f.putFile(devTC52.Serial, "/sdcard/r.txt", []byte("report"))
	// Bad labels (u07) are refused before anything is queued.
	if rpcErr := callToolRPC(t, app, "adb_logcat", `{"host":"tc52","agent_name":"x","title":"`+strings.Repeat("長", maxTitleRunes+1)+`"}`); rpcErr == nil {
		t.Fatal("over-long title accepted")
	}
	app.mu.RLock()
	queued := len(app.requests)
	app.mu.RUnlock()
	if queued != 0 {
		t.Fatalf("queued %d requests on a bad title", queued)
	}

	out, _ := callTool(t, app, "adb_pull", `{"host":"tc52","agent_name":"claude","remote_path":"/sdcard/r.txt","client_request_id":"k1"}`)
	id := out["request_id"].(string)
	approveOK(t, app, id)
	prefix := id[:len(id)-2]
	fetched, isErr := callTool(t, app, "adb_fetch_artifact", `{"request_id":"`+prefix+`"}`)
	if isErr || fetched["request_id"] != id {
		t.Fatalf("fetch by prefix: %v", fetched)
	}
	// Same key, same operation: the old request (deduplicated).
	again, _ := callTool(t, app, "adb_pull", `{"host":"tc52","agent_name":"claude","remote_path":"/sdcard/r.txt","client_request_id":"k1"}`)
	if again["request_id"] != id || again["deduplicated"] != true {
		t.Fatalf("retry: %v", again)
	}
	// Same key, another operation: refused.
	conflict, isErr := callTool(t, app, "adb_screencap", `{"host":"tc52","agent_name":"claude","client_request_id":"k1"}`)
	if !isErr || conflict["error_kind"] != "idempotency_conflict" {
		t.Fatalf("conflict: %v", conflict)
	}
	// Sent bytes are content-addressed: a retry of the same push is the same request.
	payload := base64.StdEncoding.EncodeToString([]byte("same"))
	p1, _ := callTool(t, app, "adb_push", `{"host":"tc52","agent_name":"claude","content_base64":"`+payload+`","remote_path":"/sdcard/s","client_request_id":"k2"}`)
	p2, _ := callTool(t, app, "adb_push", `{"host":"tc52","agent_name":"claude","content_base64":"`+payload+`","remote_path":"/sdcard/s","client_request_id":"k2"}`)
	if p1["request_id"] != p2["request_id"] || p2["deduplicated"] != true {
		t.Fatalf("push retry: %v / %v", p1, p2)
	}
}

// TestADBIgnoresConnEnv (u10 x adb): workDir / PATH / env are SSH only. An
// adb row drops them on save, the config file refuses them, list_hosts says
// no AI session, and the adb shell command runs without a cd / export
// prefix.
func TestADBIgnoresConnEnv(t *testing.T) {
	app := newADBTestApp(t)
	f := newFakeADB(t, devTC52)
	saved := addTestConnection(t, app, Connection{Name: "tc52", Type: "ADB", AdbPath: f.path, AdbSerial: devTC52.Serial,
		WorkDir: "/sdcard", PathPrepend: []string{"/data/local/tmp"}, Env: []string{"A=1"}})
	if saved.WorkDir != "" || len(saved.PathPrepend) != 0 || len(saved.Env) != 0 {
		t.Fatalf("adb row kept u10 fields: %+v", saved)
	}
	if got := wrapCommandForConn(Connection{Type: "ADB", WorkDir: "/sdcard", Env: []string{"A=1"}}, "ls"); got != "ls" {
		t.Fatalf("adb command wrapped: %q", got)
	}

	strPtr := func(v string) *string { return &v }
	errs := (ConnectionConfig{Name: "tc52", Type: strPtr("adb"), AdbSerial: strPtr(devTC52.Serial), WorkDir: strPtr("/sdcard")}).validate()
	if !slices.ContainsFunc(errs, func(e string) bool { return strings.Contains(e, "workDir は type: adb では書けません") }) {
		t.Fatalf("config errors: %v", errs)
	}

	out, _ := callTool(t, app, "list_hosts", `{}`)
	h := out["hosts"].([]any)[0].(map[string]any)
	if h["ai_session_available"] != false || h["cwd"] != nil || h["env_names"] != nil {
		t.Fatalf("adb host entry: %v", h)
	}

	q := execADB(t, app, "tc52", "ls /sdcard")
	approveOK(t, app, q["request_id"].(string))
	for _, call := range f.deviceCalls() {
		if slices.Contains(call, "shell") && strings.Contains(strings.Join(call, " "), "cd --") {
			t.Fatalf("adb shell got a cd prefix: %v", call)
		}
	}
}
