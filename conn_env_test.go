package main

// Tests for the per-connection working directory and environment
// (phase9-ux.md u10).

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestValidateConnEnv(t *testing.T) {
	ok := []Connection{
		{},
		{WorkDir: "/srv/app"},
		{WorkDir: "~"},
		{WorkDir: "~/work dir/it's"},
		{PathPrepend: []string{"/opt/go/bin", "~/.local/bin"}, Env: []string{"LANG=C.UTF-8", "EMPTY=", "EQ=a=b"}},
	}
	for _, c := range ok {
		if field, msg := validateConnEnv(c); field != "" {
			t.Errorf("%+v rejected: %s %s", c, field, msg)
		}
	}
	bad := []struct {
		conn  Connection
		field string
	}{
		{Connection{WorkDir: "relative/dir"}, "workDir"},
		{Connection{WorkDir: "~user/x"}, "workDir"},
		{Connection{WorkDir: "/a\nrm -rf /"}, "workDir"},
		{Connection{PathPrepend: []string{"/a:/b"}}, "pathPrepend"},
		{Connection{PathPrepend: []string{"bin"}}, "pathPrepend"},
		{Connection{Env: []string{"NOEQUALS"}}, "env"},
		{Connection{Env: []string{"1BAD=x"}}, "env"},
		{Connection{Env: []string{"PATH=/x"}}, "env"},
		{Connection{Env: []string{"A=1", "A=2"}}, "env"},
		{Connection{Env: []string{"A=line\nnext"}}, "env"},
	}
	for _, b := range bad {
		if field, _ := validateConnEnv(b.conn); field != b.field {
			t.Errorf("%+v: field=%q want %q", b.conn, field, b.field)
		}
	}
	many := Connection{}
	for range connPathPrependMax + 1 {
		many.PathPrepend = append(many.PathPrepend, "/x")
	}
	if field, _ := validateConnEnv(many); field != "pathPrepend" {
		t.Errorf("too many paths: %q", field)
	}
}

func TestWrapCommandForConn(t *testing.T) {
	plain := Connection{Type: "SSH"}
	if got := wrapCommandForConn(plain, "uptime"); got != "uptime" {
		t.Fatalf("no settings must leave the command alone: %q", got)
	}
	conn := Connection{Type: "SSH", WorkDir: "~/app's dir", PathPrepend: []string{"/opt/go/bin", "~/.local/bin"},
		Env: []string{"ZED=last", "LANG=C.UTF-8"}}
	got := wrapCommandForConn(conn, "go version")
	want := `cd -- "$HOME"/'app'\''s dir' || { echo 'ssh-gete: 接続先の作業フォルダ（workDir）に移動できないため実行しませんでした' >&2; exit 201; }` + "\n" +
		`export PATH='/opt/go/bin':"$HOME"/'.local/bin':"$PATH"` + "\n" +
		`export LANG='C.UTF-8'` + "\n" +
		`export ZED='last'` + "\n" +
		"go version"
	if got != want {
		t.Fatalf("wrapped:\n%s\nwant:\n%s", got, want)
	}
	serial := Connection{Type: "Serial", WorkDir: "/x", Env: []string{"A=b"}}
	if got := wrapCommandForConn(serial, "x"); got != "x" {
		t.Fatalf("serial: %q", got)
	}
}

// The wrapped script really does what it says in a POSIX shell: it starts in
// workDir, PATH and the variables are set, and a missing workDir stops the
// command (exit 201) instead of running it elsewhere.
func TestWrapCommandForConnInPOSIXShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		// The wrapper targets the remote POSIX shell. On a Windows runner "sh"
		// is MSYS, which rewrites paths (/c/Users/...) and PATH, so the exact
		// output this test pins cannot match there; Linux and macOS run it.
		t.Skip("MSYS sh rewrites paths and PATH")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	home := t.TempDir()
	work := filepath.Join(home, "app's dir")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(conn Connection, command string) (string, int) {
		t.Helper()
		cmd := exec.Command(sh, "-c", wrapCommandForConn(conn, command))
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		out, err := cmd.CombinedOutput()
		code := 0
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), code
	}
	conn := Connection{Type: "SSH", WorkDir: "~/app's dir", PathPrepend: []string{"/opt/go/bin"}, Env: []string{"GREETING=it's $HOME"}}
	out, code := run(conn, `pwd; echo "$PATH"; printf '%s\n' "$GREETING"`)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 3 || lines[0] != work || lines[1] != "/opt/go/bin:/usr/bin:/bin" || lines[2] != "it's $HOME" {
		t.Fatalf("code=%d out=%q", code, out)
	}
	conn.WorkDir = "/does/not/exist"
	out, code = run(conn, "echo RAN; touch marker")
	if code != connWorkDirExitCode || strings.Contains(out, "RAN") || !strings.Contains(out, "workDir") {
		t.Fatalf("missing workDir: code=%d out=%q", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, "marker")); err == nil {
		t.Fatal("command ran although cd failed")
	}
}

func TestConnAIPreludes(t *testing.T) {
	conn := Connection{Type: "SSH", WorkDir: "/var/www", PathPrepend: []string{"/opt/bin"}, Env: []string{"FOO=bar"}}
	if got := connAIExecPrelude(conn); got != "export PATH='/opt/bin':\"$PATH\"\nexport FOO='bar'\n" {
		t.Fatalf("exec prelude = %q", got)
	}
	if got := connAIExecProbe(conn); !strings.HasSuffix(got, "cd -- '/var/www' 2>/dev/null || exit 201\npwd -P\n") {
		t.Fatalf("probe = %q", got)
	}
	if got := connAIExecProbe(Connection{Type: "SSH"}); got != "pwd -P\n" {
		t.Fatalf("empty probe = %q", got)
	}
	shell := connAIShellPrelude(conn)
	if strings.ContainsAny(shell, "\r\n") || !strings.HasPrefix(shell, "cd -- '/var/www' 2>/dev/null; ") || !strings.HasSuffix(shell, "export FOO='bar'; ") {
		t.Fatalf("shell prelude = %q", shell)
	}
	if connAIShellPrelude(Connection{Type: "SSH"}) != "" {
		t.Fatal("empty shell prelude")
	}
}

// Saved, reloaded from SQLite, validated, and cleared for serial rows.
func TestSaveConnectionWorkDirAndEnv(t *testing.T) {
	app := newTestApp(t)
	saved := addTestConnection(t, app, Connection{Name: "build", Host: "10.0.0.5", User: "ci",
		WorkDir: " /srv/build ", PathPrepend: []string{" /opt/go/bin ", ""}, Env: []string{" GOFLAGS=-mod=mod", ""}})
	if saved.WorkDir != "/srv/build" || !slices.Equal(saved.PathPrepend, []string{"/opt/go/bin"}) || !slices.Equal(saved.Env, []string{"GOFLAGS=-mod=mod"}) {
		t.Fatalf("saved = %+v", saved)
	}
	conns, err := app.store.loadConnections()
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(conns, func(c Connection) bool { return c.ID == saved.ID })
	if idx < 0 || conns[idx].WorkDir != "/srv/build" || !slices.Equal(conns[idx].PathPrepend, saved.PathPrepend) || !slices.Equal(conns[idx].Env, saved.Env) {
		t.Fatalf("reloaded = %+v", conns)
	}
	// The JSON the GUI / web admin receives.
	raw, _ := json.Marshal(saved)
	for _, key := range []string{`"workDir":"/srv/build"`, `"pathPrepend":["/opt/go/bin"]`, `"env":["GOFLAGS=-mod=mod"]`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("json lacks %s: %s", key, raw)
		}
	}

	// The approval screen shows them (names only for env).
	req := queueOn(t, app, saved, "make", "agent")
	target := app.GetApprovalTarget(req.ID)
	if target.WorkDir != "/srv/build" || !slices.Equal(target.PathPrepend, []string{"/opt/go/bin"}) || !slices.Equal(target.EnvNames, []string{"GOFLAGS"}) {
		t.Fatalf("approval target = %+v", target)
	}

	bad := saved
	bad.WorkDir = "relative"
	if r := app.SaveConnection(bad); r.OK || r.Code != "invalid_env" || r.Field != "workDir" {
		t.Fatalf("relative workDir accepted: %+v", r)
	}
	bad = saved
	bad.Env = []string{"PATH=/x"}
	if r := app.SaveConnection(bad); r.OK || r.Field != "env" {
		t.Fatalf("PATH in env accepted: %+v", r)
	}

	serial := addTestConnection(t, app, Connection{Name: "uart", Type: "Serial", SerialPort: "/dev/ttyUSB0", WorkDir: "/x", Env: []string{"A=b"}})
	if serial.WorkDir != "" || len(serial.Env) != 0 || len(serial.PathPrepend) != 0 {
		t.Fatalf("serial kept env: %+v", serial)
	}
}

// execute_command runs the agent's command behind the connection's cd and
// exports; the request keeps the agent's command (risk, approval and
// modified_by_human are about that), and list_hosts shows the settings.
func TestExecuteCommandAppliesConnectionEnv(t *testing.T) {
	app := newTestApp(t)
	srv := newSSHTestServer(t)
	conn := srv.Connection("lab")
	conn.WorkDir = "/srv/app"
	conn.PathPrepend = []string{"/opt/go/bin"}
	conn.Env = []string{"API_TOKEN=s3cret-value"}
	addTrustedConnection(t, app, conn)
	token := issueAgentToken(t, app, "trusted")
	app.setAgentApprovalBypass("trusted", true)

	out, _ := callToolAuth(t, app, token, "execute_command", `{"host":"lab","command":"echo hi","agent_name":"trusted"}`)
	if out["auto_executed"] != true || out["modified_by_human"] == true || out["requested_command"] != "echo hi" || out["executed_command"] != "echo hi" {
		t.Fatalf("execute = %v", out)
	}
	execs := srv.Execs()
	want := wrapCommandForConn(conn, "echo hi")
	if len(execs) == 0 || execs[len(execs)-1] != want || !strings.HasPrefix(want, "cd -- '/srv/app' ||") {
		t.Fatalf("exec log = %q, want last %q", execs, want)
	}

	hosts, _ := callTool(t, app, "list_hosts", `{}`)
	raw := mustJSON(t, hosts)
	if strings.Contains(raw, "s3cret-value") {
		t.Fatalf("list_hosts leaked an env value: %s", raw)
	}
	var lab map[string]any
	for _, h := range hosts["hosts"].([]any) {
		if row := h.(map[string]any); row["name"] == "lab" {
			lab = row
		}
	}
	if lab == nil || lab["cwd"] != "/srv/app" || lab["ai_session_available"] != false || lab["ai_session_shell"] != false {
		t.Fatalf("lab = %v", lab)
	}
	if p := lab["path_prepend"].([]any); len(p) != 1 || p[0] != "/opt/go/bin" {
		t.Fatalf("path_prepend = %v", lab["path_prepend"])
	}
	if names := lab["env_names"].([]any); len(names) != 1 || names[0] != "API_TOKEN" {
		t.Fatalf("env_names = %v", lab["env_names"])
	}

	settings := defaultAISessionSettings()
	settings.Enabled = true
	settings.ShellConnIDs = []string{app.conns[slices.IndexFunc(app.conns, func(c Connection) bool { return c.Name == "lab" })].ID}
	if r := app.SaveAISessionSettings(settings); !r.OK {
		t.Fatal(r)
	}
	hosts, _ = callTool(t, app, "list_hosts", `{}`)
	for _, h := range hosts["hosts"].([]any) {
		if row := h.(map[string]any); row["name"] == "lab" && (row["ai_session_available"] != true || row["ai_session_shell"] != true) {
			t.Fatalf("after enabling: %v", row)
		}
	}
}

// The disabled error and the tool descriptions say where a person turns AI
// sessions on, and list_hosts / execute_command describe cwd.
func TestAISessionEnableLocationIsDocumented(t *testing.T) {
	app := newTestApp(t)
	addTestConnection(t, app, Connection{Name: "web-01", Host: "10.0.0.9", User: "u"})
	token := issueAgentToken(t, app, aiTestAgent)
	out, isErr := callToolAuth(t, app, token, "open_session", `{"host":"web-01","reason":"x"}`)
	msg, _ := out["message"].(string)
	if !isErr || out["error_kind"] != "ai_session_disabled" || !strings.Contains(msg, "「AI セッション」→「設定」") || !strings.Contains(msg, "aiSession.enabled") {
		t.Fatalf("disabled error = %v", out)
	}
	descs := map[string]string{}
	for _, tool := range mcpTools() {
		descs[tool["name"].(string)] = tool["description"].(string)
	}
	for name, want := range map[string][]string{
		"open_session":    {"「AI セッション」→「設定」", "aiSession.enabled", "ai_session_available"},
		"list_hosts":      {"cwd", "ai_session_available"},
		"execute_command": {"作業フォルダ", "201"},
	} {
		for _, w := range want {
			if !strings.Contains(descs[name], w) {
				t.Errorf("%s description lacks %q: %s", name, w, descs[name])
			}
		}
	}
}

func TestAISessionExecAppliesConnectionEnvOverSSH(t *testing.T) {
	srv := newSSHTestServer(t)
	app := newTestApp(t)
	conn := srv.Connection("lab")
	conn.WorkDir = "/var/www"
	conn.PathPrepend = []string{"/opt/tool/bin"}
	conn.Env = []string{"FOO=bar", "LANG=C"}
	conn = addTrustedConnection(t, app, conn)
	issueAgentToken(t, app, aiTestAgent)
	settings := defaultAISessionSettings()
	settings.Enabled = true
	if r := app.SaveAISessionSettings(settings); !r.OK {
		t.Fatal(r)
	}
	if r := app.setAgentApprovalBypass(aiTestAgent, true); !r.OK {
		t.Fatal(r)
	}
	call := func(name string, args map[string]any) (map[string]any, bool) {
		t.Helper()
		raw, _ := json.Marshal(args)
		out, rpcErr, handled := app.callAISessionTool(context.Background(), aiTestCaller(app), toolCallParams{Name: name, Arguments: raw})
		if !handled || rpcErr != nil {
			t.Fatalf("%s: %v", name, rpcErr)
		}
		var res struct {
			IsError           bool           `json:"isError"`
			StructuredContent map[string]any `json:"structuredContent"`
		}
		_ = json.Unmarshal([]byte(mustJSON(t, out)), &res)
		return res.StructuredContent, res.IsError
	}
	open, isErr := call("open_session", map[string]any{"host": conn.Name, "reason": "test"})
	if isErr || open["cwd"] != "/var/www" {
		t.Fatalf("open = %v", open)
	}
	id := open["session_id"].(string)
	n := 0
	send := func(line string) map[string]any {
		t.Helper()
		n++
		out, _ := call("send_line", map[string]any{"session_id": id, "line": line, "client_request_id": "l" + string(rune('0'+n))})
		return out
	}
	if v := send("printenv FOO"); v["state"] != stateAutoSucceeded || !strings.Contains(v["output"].(string), "bar") {
		t.Fatalf("printenv FOO = %v", v)
	}
	if v := send("printenv PATH"); !strings.Contains(mustJSON(t, v), "/opt/tool/bin:") {
		t.Fatalf("printenv PATH = %v", v)
	}
	if v := send("pwd"); !strings.Contains(v["output"].(string), "/var/www\n") {
		t.Fatalf("pwd = %v", v)
	}
	// The agent's own export still wins over the connection's (LANG is a
	// safe name, so the export itself needs no approval).
	if v := send("export LANG=ja_JP.UTF-8"); v["state"] != stateAutoSucceeded {
		t.Fatalf("export = %v", v)
	}
	if v := send("printenv LANG"); !strings.Contains(mustJSON(t, v), "ja_JP.UTF-8") {
		t.Fatalf("override = %v", v)
	}
	call("close_session", map[string]any{"session_id": id})

	// A workDir that does not exist fails the open with workdir_missing.
	conn.WorkDir = "/nope"
	if r := app.SaveConnection(conn); !r.OK {
		t.Fatal(r)
	}
	out, isErr := call("open_session", map[string]any{"host": conn.Name, "reason": "test"})
	if !isErr || out["error_kind"] != "connect_failed" || !strings.Contains(mustJSON(t, out), aiErrorKindWorkDirMissing) {
		t.Fatalf("missing workDir open = %v", out)
	}
}

func TestConfigConnectionWorkDirEnvAndAISession(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"relative workDir", "version: 1\nconnections:\n  - {name: a, host: h, user: u, workDir: rel}\n", "workDir"},
		{"PATH in env", "version: 1\nconnections:\n  - {name: a, host: h, user: u, env: {PATH: /x}}\n", "pathPrepend"},
		{"serial workDir", "version: 1\nconnections:\n  - {name: s, type: serial, serialPort: /dev/ttyUSB0, workDir: /x}\n", "workDir は type: ssh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if msg := loadConfigErr(t, tc.body); !strings.Contains(msg, tc.want) {
				t.Fatalf("error %q does not mention %q", msg, tc.want)
			}
		})
	}

	app := newConfigTestApp(t)
	body := `version: 1
aiSession:
  enabled: true
connections:
  - name: build
    host: 10.0.0.5
    user: ci
    workDir: ~/src/app
    pathPrepend: [/usr/local/go/bin, ~/.cargo/bin]
    env:
      LANG: C.UTF-8
      GOFLAGS: -mod=mod
`
	if app.aiMgr().Settings().Enabled {
		t.Fatal("AI sessions must stay disabled by default")
	}
	report, err := applyConfig(app, mustLoadConfig(t, body), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, ok := connByName(t, app, "build")
	if !ok || conn.WorkDir != "~/src/app" || !slices.Equal(conn.PathPrepend, []string{"/usr/local/go/bin", "~/.cargo/bin"}) ||
		!slices.Equal(conn.Env, []string{"GOFLAGS=-mod=mod", "LANG=C.UTF-8"}) {
		t.Fatalf("conn = %+v", conn)
	}
	if !app.aiMgr().Settings().Enabled || !slices.Contains(report.Overridden, "aiSession [enabled]") {
		t.Fatalf("aiSession not applied: %+v", report)
	}
	// Seed mode: a person who turns it off in the GUI keeps it off on the
	// next start with the same file.
	off := app.aiMgr().Settings()
	off.Enabled = false
	if r := app.SaveAISessionSettings(off); !r.OK {
		t.Fatal(r)
	}
	report, err = applyConfig(app, mustLoadConfig(t, body), nil, nil)
	if err != nil || app.aiMgr().Settings().Enabled || !slices.Contains(report.Kept, "aiSession") {
		t.Fatalf("seed re-applied aiSession: %+v %v", report, err)
	}
	// Enforce mode re-applies it.
	if _, err := applyConfig(app, mustLoadConfig(t, "apply: enforce\n"+body), nil, nil); err != nil || !app.aiMgr().Settings().Enabled {
		t.Fatalf("enforce: %v enabled=%v", err, app.aiMgr().Settings().Enabled)
	}
}

// The headless Web admin saves the fields through the same call layer as the
// GUI; the audit names the changed fields but never an env value.
func TestWebAdminSavesConnectionEnv(t *testing.T) {
	app, h, log := newWebTestHandler(t)
	conn := Connection{Name: "build", Type: "SSH", Host: "127.0.0.1", Port: 1, User: "ci"}
	argsJSON, _ := json.Marshal([]any{conn})
	var saved struct{ Result ActionResult }
	if err := json.Unmarshal(postCall(t, h, "SaveConnection", string(argsJSON)).Body.Bytes(), &saved); err != nil || !saved.Result.OK {
		t.Fatalf("save: %+v %v", saved, err)
	}
	stored, _ := app.connectionByID(saved.Result.ID)
	stored.WorkDir = "/srv/build"
	stored.Env = []string{"DEPLOY_TOKEN=very-secret-env"}
	argsJSON, _ = json.Marshal([]any{stored})
	if err := json.Unmarshal(postCall(t, h, "SaveConnection", string(argsJSON)).Body.Bytes(), &saved); err != nil || !saved.Result.OK {
		t.Fatalf("update: %+v %v", saved, err)
	}
	r := log.last(t, "SaveConnection")
	if !strings.Contains(r.Detail, "changed=env,workDir") || strings.Contains(r.Detail, "very-secret-env") {
		t.Fatalf("audit detail = %q", r.Detail)
	}
	got, _ := app.connectionByID(saved.Result.ID)
	if got.WorkDir != "/srv/build" || !slices.Equal(got.Env, stored.Env) {
		t.Fatalf("stored = %+v", got)
	}
}
