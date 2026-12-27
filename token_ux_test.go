package main

// u01 (docs/spec/phase9-ux.md): token grace after a rotation, the reason in
// a 401, the --print-mcp-token / --issue-agent-token commands and the CLI
// hints of the settings page.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const toolsListBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// unauthorizedReason asserts a 401 and returns error.data.reason.
func unauthorizedReason(t *testing.T, app *App, auth string) (string, map[string]any, string) {
	t.Helper()
	rec := app.serveTest(t, mcpCall{body: toolsListBody, auth: auth})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("auth %q: status %d, want 401: %s", auth, rec.Code, rec.Body.String())
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("401 without WWW-Authenticate")
	}
	var resp struct {
		Error struct {
			Code    int            `json:"code"`
			Message string         `json:"message"`
			Data    map[string]any `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error.Code != -32001 || !strings.HasPrefix(resp.Error.Message, "unauthorized") {
		t.Fatalf("401 body: %s", rec.Body.String())
	}
	reason, _ := resp.Error.Data["reason"].(string)
	// RFC 6750 3.1: an error code only when credentials were sent.
	hasErr := strings.Contains(rec.Header().Get("WWW-Authenticate"), "error=")
	if hasErr != (reason != authMissing) {
		t.Fatalf("reason %q: WWW-Authenticate %q", reason, rec.Header().Get("WWW-Authenticate"))
	}
	return reason, resp.Error.Data, resp.Error.Message
}

func authOK(t *testing.T, app *App, token string) bool {
	t.Helper()
	return app.serveTest(t, mcpCall{body: toolsListBody, auth: "Bearer " + token}).Code == http.StatusOK
}

// advanceClock makes app.clock() return now+d from here on.
func advanceClock(app *App, d time.Duration) {
	at := time.Now().Add(d)
	app.mu.Lock()
	app.now = func() time.Time { return at }
	app.mu.Unlock()
}

func TestUnauthorizedExplainsWhy(t *testing.T) {
	app := newTestApp(t)
	token := enableBearer(t, app)
	app.mu.RLock()
	port := app.mcp.Port
	app.mu.RUnlock()

	reason, data, _ := unauthorizedReason(t, app, "")
	if reason != authMissing {
		t.Fatalf("no header: reason %q", reason)
	}
	if p, _ := data["port"].(float64); int(p) != port {
		t.Fatalf("data.port = %v, want %d", data["port"], port)
	}
	if data["mcp_path"] != "/mcp" || !strings.Contains(data["hint"].(string), "--print-mcp-token") {
		t.Fatalf("data: %v", data)
	}
	// The --issue-agent-token hint must say it re-issues (rotates) the
	// token, not that it only checks it (final audit).
	if hint := data["hint"].(string); !strings.Contains(hint, "作り直して新しい値を表示") ||
		!strings.Contains(hint, "猶予の間だけ") || strings.Contains(hint, "（エージェントトークン）で確かめられます") {
		t.Fatalf("hint wording: %s", hint)
	}
	if reason, _, _ := unauthorizedReason(t, app, "Basic abc"); reason != authMalformed {
		t.Fatalf("Basic: reason %q", reason)
	}
	if reason, _, _ := unauthorizedReason(t, app, "Bearer "); reason != authMalformed {
		t.Fatalf("empty Bearer: reason %q", reason)
	}
	reason, _, msg := unauthorizedReason(t, app, "Bearer not-"+token)
	if reason != authMismatch {
		t.Fatalf("wrong token: reason %q", reason)
	}
	// The mismatch text names the port, so a client pointed at another
	// ssh-gete can tell.
	if !strings.Contains(msg, fmt.Sprintf("ポート %d ", port)) {
		t.Fatalf("message without port: %s", msg)
	}
	if !strings.Contains(msg, "別の ssh-gete") {
		t.Fatalf("message without the other-instance hint: %s", msg)
	}
	// The audit endpoint answers the same way.
	rec := app.serveTest(t, mcpCall{method: http.MethodGet, path: "/audit/events", auth: "Bearer x"})
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), authMismatch) {
		t.Fatalf("audit 401: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSharedTokenGraceAfterRegenerate(t *testing.T) {
	app := newTestApp(t)
	first := enableBearer(t, app)
	second := enableBearer(t, app)
	if first == second {
		t.Fatal("same token twice")
	}
	if !authOK(t, app, second) {
		t.Fatal("new token refused")
	}
	if !authOK(t, app, first) {
		t.Fatal("old token refused inside the grace")
	}
	if until := app.GetMCPSettings().PrevTokenUntil; until == "" {
		t.Fatal("prevTokenUntil not shown during the grace")
	}
	advanceClock(app, defaultTokenGraceMinutes*time.Minute+time.Second)
	if reason, _, _ := unauthorizedReason(t, app, "Bearer "+first); reason != authRotated {
		t.Fatalf("old token after the grace: reason %q", reason)
	}
	if !authOK(t, app, second) {
		t.Fatal("new token refused after the grace")
	}
	if app.GetMCPSettings().PrevTokenUntil != "" {
		t.Fatal("prevTokenUntil shown after the grace")
	}
}

func TestSharedTokenGraceOffAndViaSave(t *testing.T) {
	app := newTestApp(t)
	first := enableBearer(t, app)
	settings := app.GetMCPSettings()
	settings.TokenGraceMinutes = 0
	settings.TokenInput = "typed-token-0123456789abcdef0123456789"
	if r := app.SaveMCPSettings(settings); !r.OK {
		t.Fatalf("save: %s", r.Message)
	}
	if got := app.GetMCPSettings().TokenGraceMinutes; got != 0 {
		t.Fatalf("grace = %d, want 0", got)
	}
	if reason, _, _ := unauthorizedReason(t, app, "Bearer "+first); reason != authRotated {
		t.Fatalf("grace 0: old token reason %q", reason)
	}
	if !authOK(t, app, "typed-token-0123456789abcdef0123456789") {
		t.Fatal("typed token refused")
	}

	// A typed replacement with the grace on keeps the old one briefly.
	settings = app.GetMCPSettings()
	settings.TokenGraceMinutes = 5
	settings.TokenInput = "typed-token-second-0123456789abcdef01"
	if r := app.SaveMCPSettings(settings); !r.OK {
		t.Fatalf("save: %s", r.Message)
	}
	if !authOK(t, app, "typed-token-0123456789abcdef0123456789") {
		t.Fatal("old typed token refused inside the grace")
	}
	advanceClock(app, 5*time.Minute+time.Second)
	if authOK(t, app, "typed-token-0123456789abcdef0123456789") {
		t.Fatal("old typed token accepted after a 5 minute grace")
	}
}

func TestAgentTokenGraceAndRevoke(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	first := issueAgentToken(t, app, "builder")
	second := issueAgentToken(t, app, "builder")
	if !authOK(t, app, second) || !authOK(t, app, first) {
		t.Fatal("new or graced agent token refused")
	}
	// The graced token still speaks for its agent (and only for it).
	name, hash, ok := app.lookupAgentToken(first)
	if !ok || name != "builder" || hash != hashAgentToken(first) {
		t.Fatalf("graced lookup = %q %q %v", name, hash, ok)
	}
	advanceClock(app, defaultTokenGraceMinutes*time.Minute+time.Second)
	if reason, _, _ := unauthorizedReason(t, app, "Bearer "+first); reason != authRotated {
		t.Fatalf("old agent token after the grace: reason %q", reason)
	}
	if r := app.RevokeAgentToken("builder"); !r.OK {
		t.Fatalf("revoke: %s", r.Message)
	}
	if reason, _, _ := unauthorizedReason(t, app, "Bearer "+second); reason != authRevoked {
		t.Fatalf("revoked agent token: reason %q", reason)
	}
}

func TestRevokeEndsAgentGrace(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	first := issueAgentToken(t, app, "ops")
	issueAgentToken(t, app, "ops")
	if r := app.RevokeAgentToken("ops"); !r.OK {
		t.Fatalf("revoke: %s", r.Message)
	}
	if authOK(t, app, first) {
		t.Fatal("a graced token survived the revoke")
	}
}

func TestTokensNeverLogged(t *testing.T) {
	app := newTestApp(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	shared := enableBearer(t, app)
	agent := issueAgentToken(t, app, "quiet")
	rotatedShared := shared
	shared = enableBearer(t, app)
	for _, auth := range []string{"Bearer " + shared, "Bearer " + agent, "Bearer wrong-secret-value-123", "Bearer " + rotatedShared, ""} {
		app.serveTest(t, mcpCall{body: toolsListBody, auth: auth})
	}
	advanceClock(app, time.Hour)
	app.serveTest(t, mcpCall{body: toolsListBody, auth: "Bearer " + rotatedShared})
	out := buf.String()
	for _, secret := range []string{shared, agent, rotatedShared, "wrong-secret-value-123"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log contains a token: %s", out)
		}
	}
	if !strings.Contains(out, "mcp: 401 "+authRotated) {
		t.Fatalf("401 reason not logged: %s", out)
	}
}

func TestPrintMCPTokenCommand(t *testing.T) {
	app := newTestApp(t)
	var out, errOut bytes.Buffer
	if code := printMCPTokenCommand(&out, &errOut, app.dbPath); code != exitRuntime || out.Len() != 0 {
		t.Fatalf("no token yet: exit %d out %q", code, out.String())
	}
	token := enableBearer(t, app)
	out.Reset()
	// Runs while the app holds the database (read-only open).
	if code := printMCPTokenCommand(&out, &errOut, app.dbPath); code != exitOK || strings.TrimSpace(out.String()) != token {
		t.Fatalf("print: exit %d out %q err %q", code, out.String(), errOut.String())
	}
	t.Setenv("SSH_GETE_TOKEN", "from-env-token")
	out.Reset()
	if code := printMCPTokenCommand(&out, &errOut, app.dbPath); code != exitOK || strings.TrimSpace(out.String()) != "from-env-token" {
		t.Fatalf("env: exit %d out %q", code, out.String())
	}
	out.Reset()
	t.Setenv("SSH_GETE_TOKEN", "")
	if code := printMCPTokenCommand(&out, &errOut, filepath.Join(t.TempDir(), "none.sqlite")); code != exitRuntime {
		t.Fatalf("missing db: exit %d", code)
	}
}

func TestIssueAgentTokenCommandReachesRunningApp(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	// Make sure the app has looked at the store once (baseline).
	app.lookupAgentToken(agentTokenPrefix + "nothing")

	var out, errOut bytes.Buffer
	if code := issueAgentTokenCommand(&out, &errOut, app.dbPath, "cli-agent"); code != exitOK {
		t.Fatalf("issue: exit %d err %q", code, errOut.String())
	}
	first := strings.TrimSpace(out.String())
	if !strings.HasPrefix(first, agentTokenPrefix) {
		t.Fatalf("issued %q", first)
	}
	if strings.Contains(errOut.String(), first) {
		t.Fatal("the token went to stderr too")
	}
	name, _, ok := app.lookupAgentToken(first)
	if !ok || name != "cli-agent" {
		t.Fatalf("running app does not know the CLI token: %q %v", name, ok)
	}
	found := false
	for _, tok := range app.ListAgentTokens() {
		found = found || tok.AgentName == "cli-agent"
	}
	if !found {
		t.Fatal("CLI token not listed")
	}

	// A re-issue from the CLI: the running app keeps the old one in grace.
	out.Reset()
	if code := issueAgentTokenCommand(&out, &errOut, app.dbPath, "cli-agent"); code != exitOK {
		t.Fatalf("reissue: exit %d", code)
	}
	second := strings.TrimSpace(out.String())
	if !authOK(t, app, second) || !authOK(t, app, first) {
		t.Fatal("new or graced CLI token refused")
	}
	advanceClock(app, defaultTokenGraceMinutes*time.Minute+time.Second)
	if reason, _, _ := unauthorizedReason(t, app, "Bearer "+first); reason != authRotated {
		t.Fatalf("old CLI token after grace: %q", reason)
	}

	if code := issueAgentTokenCommand(&out, &errOut, app.dbPath, "  "); code != exitUsage {
		t.Fatalf("empty name: exit %d", code)
	}
	if code := issueAgentTokenCommand(&out, &errOut, filepath.Join(t.TempDir(), "none.sqlite"), "x"); code != exitRuntime {
		t.Fatalf("missing db: exit %d", code)
	}
}

func TestIssueAgentTokenCommandKeepsBypassFlag(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	if r := app.IssueAgentTokenWithBypass("trusted", true); !r.OK {
		t.Fatal(r.Message)
	}
	var out, errOut bytes.Buffer
	if code := issueAgentTokenCommand(&out, &errOut, app.dbPath, "trusted"); code != exitOK {
		t.Fatalf("exit %d", code)
	}
	app.lookupAgentToken(strings.TrimSpace(out.String()))
	for _, tok := range app.ListAgentTokens() {
		if tok.AgentName == "trusted" && !tok.Bypass {
			t.Fatal("re-issue from the CLI dropped the bypass flag")
		}
	}
}

func TestTokenCLIFlags(t *testing.T) {
	isolateEnv(t)
	for _, args := range [][]string{
		{"--issue-agent-token="},
		{"--issue-agent-token", "  "},
		{"--print-mcp-token", "--issue-agent-token", "a"},
		{"--print-mcp-token", "--print-admin-token"},
		{"--print-mcp-token", "--check-config"},
	} {
		if _, err := parseCLI(args, false); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	// The GUI build hands these to the headless one-shot path.
	for _, args := range [][]string{{"--print-mcp-token"}, {"--issue-agent-token", "x"}} {
		o, err := parseCLI(args, true)
		if err != nil || !o.wantsHeadless() {
			t.Fatalf("gui %v: %+v %v", args, o, err)
		}
	}
	o, err := parseCLI([]string{"--issue-agent-token", " name "}, false)
	if err != nil || o.IssueAgentToken != "name" {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestRunHeadlessPrintMCPToken(t *testing.T) {
	app := newTestApp(t)
	token := enableBearer(t, app)
	var out, errOut bytes.Buffer
	deps := headlessDeps{stdout: &out, stderr: &errOut}
	dir := filepath.Dir(app.dbPath)
	code := runHeadlessWith(context.Background(), CLIOptions{Headless: true, PrintMCPToken: true, DataDir: dir}, fstest.MapFS{}, deps)
	if code != exitOK || strings.TrimSpace(out.String()) != token {
		t.Fatalf("exit %d out %q err %q", code, out.String(), errOut.String())
	}
	out.Reset()
	code = runHeadlessWith(context.Background(), CLIOptions{Headless: true, IssueAgentToken: "hl", DataDir: dir}, fstest.MapFS{}, deps)
	if code != exitOK || !strings.HasPrefix(strings.TrimSpace(out.String()), agentTokenPrefix) {
		t.Fatalf("issue: exit %d out %q err %q", code, out.String(), errOut.String())
	}
}

func TestMCPSnapshotCLIHints(t *testing.T) {
	app := newTestApp(t)
	s := app.GetMCPSettings()
	if s.HostOS != runtime.GOOS || s.CLIPath == "" || s.DataDir != filepath.Dir(app.dbPath) || s.Headless {
		t.Fatalf("hints: os=%q cli=%q dir=%q headless=%v", s.HostOS, s.CLIPath, s.DataDir, s.Headless)
	}
	if s.TokenGraceMinutes != defaultTokenGraceMinutes {
		t.Fatalf("default grace %d", s.TokenGraceMinutes)
	}
	// Derived hints are not stored.
	if r := app.SaveMCPSettings(s); !r.OK {
		t.Fatal(r.Message)
	}
	loaded, _, _, err := app.store.loadMCPSettings(app.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.CLIPath != "" || loaded.HostOS != "" || loaded.DataDir != "" {
		t.Fatalf("hints persisted: %+v", loaded)
	}
	if loaded.TokenGraceMinutes != defaultTokenGraceMinutes {
		t.Fatalf("grace not persisted: %d", loaded.TokenGraceMinutes)
	}
}

func TestNormalizeTokenGraceMinutes(t *testing.T) {
	for in, want := range map[int]int{-1: defaultTokenGraceMinutes, 0: 0, 10: 10, 99999: maxTokenGraceMinutes} {
		if got := normalizeTokenGraceMinutes(in); got != want {
			t.Fatalf("normalize(%d) = %d, want %d", in, got, want)
		}
	}
}
