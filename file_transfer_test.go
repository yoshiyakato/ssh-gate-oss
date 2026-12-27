package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// callToolRPC runs a tools/call and returns the JSON-RPC error (nil when the
// call answered with a tool result).
func callToolRPC(t *testing.T, app *App, name string, args string) *rpcError {
	t.Helper()
	rec := app.serveTest(t, mcpCall{body: toolCall(name, args)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Error
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sftpTestClient opens an SFTP client on the test server's in-memory file
// system (to seed and inspect files).
func sftpTestClient(t *testing.T, server *sshTestServer) *sftp.Client {
	t.Helper()
	client, err := ssh.Dial("tcp", server.listener.Addr().String(), &ssh.ClientConfig{
		User:            sshTestUser,
		Auth:            []ssh.AuthMethod{ssh.Password(sshTestPassword)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sc, err := sftp.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sc.Close(); _ = client.Close() })
	return sc
}

func writeRemote(t *testing.T, sc *sftp.Client, path string, data []byte) {
	t.Helper()
	f, err := sc.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func readRemote(t *testing.T, sc *sftp.Client, path string) []byte {
	t.Helper()
	f, err := sc.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestValidateRemotePath(t *testing.T) {
	for _, ok := range []string{"/etc/app.conf", "rel/file.txt", "file", "/srv/日本語.txt", "/a/./b", "/a/..b/c"} {
		if err := validateRemotePath(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "../etc/passwd", "/srv/../etc/shadow", "a/..", `..\x`, `C:\x`, "~/x", "/tmp/", "a\x00b", "a\nb", "a\u202eb", "a\u200bb", strings.Repeat("a", maxRemotePathLen+1)} {
		if err := validateRemotePath(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRedactOutput(t *testing.T) {
	got := redactOutput("token=abc123 user=me\ntoken=zzz", []string{`token=(\S+)`})
	if got != "token=[REDACTED] user=me\ntoken=[REDACTED]" {
		t.Fatalf("group redaction: %q", got)
	}
	got = redactOutput("https://bucket.s3/x?X-Amz-Signature=deadbeef&a=1", []string{`X-Amz-Signature=[0-9a-f]+`})
	if got != "https://bucket.s3/x?[REDACTED]&a=1" {
		t.Fatalf("whole-match redaction: %q", got)
	}
	got = redactOutput("pw1 pw2", []string{`pw1`, `pw2`})
	if got != "[REDACTED] [REDACTED]" {
		t.Fatalf("several patterns: %q", got)
	}
	// A match where group 1 did not take part is redacted whole.
	got = redactOutput("token=abc AKIAABCDEFGHIJKLMNOP", []string{`token=(\S+)|AKIA[0-9A-Z]{16}`})
	if got != "token=[REDACTED] [REDACTED]" {
		t.Fatalf("alternation without the group: %q", got)
	}
	// A secret cut by MaxOutputKB: its leading part no longer matches, so
	// the incomplete last line before the marker is redacted too.
	cut := "ok line\nkey AKIAABCD\n" + outputTruncatedMarker
	got = redactStream(cut, []string{`AKIA[0-9A-Z]{16}`})
	if got != "ok line\n[REDACTED]\n"+outputTruncatedMarker {
		t.Fatalf("truncated tail: %q", got)
	}
	if got := redactStream("AKIAABCD", []string{`AKIA[0-9A-Z]{16}`}); got != "AKIAABCD" {
		t.Fatalf("untruncated stream changed: %q", got)
	}
	if got := redactStream(cut, nil); got != cut {
		t.Fatalf("no patterns changed the stream: %q", got)
	}
	if err := validateRedactPatterns([]string{`a*`}); err == nil {
		t.Fatal("pattern matching the empty string accepted")
	}
	if err := validateRedactPatterns([]string{`(`}); err == nil {
		t.Fatal("invalid regexp accepted")
	}
	if err := validateRedactPatterns([]string{""}); err == nil {
		t.Fatal("empty pattern accepted")
	}
	many := make([]string, maxRedactPatterns+1)
	for i := range many {
		many[i] = "x"
	}
	if err := validateRedactPatterns(many); err == nil {
		t.Fatal("too many patterns accepted")
	}
}

func TestPutFileApprovedWritesViaSFTP(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	content := []byte("hello\x00binary\xff")
	b64 := base64.StdEncoding.EncodeToString(content)

	out, isErr := callTool(t, app, "put_file", mustJSON(t, map[string]any{
		"host": "files", "path": "/upload.bin", "content_base64": b64, "agent_name": "claude", "reason": "deploy",
		"sha256": sha256Hex(content),
	}))
	if isErr || out["state"] != statePending || out["requires_approval"] != true {
		t.Fatalf("put_file answer: %v", out)
	}
	tr := out["transfer"].(map[string]any)
	if tr["direction"] != "put" || tr["path"] != "/upload.bin" || tr["size"].(float64) != float64(len(content)) || tr["sha256"] != sha256Hex(content) {
		t.Fatalf("transfer view: %v", tr)
	}
	id := out["request_id"].(string)
	req, _ := app.findRequest(id)
	if req.Transfer == nil || req.Risk != "High" || !strings.HasPrefix(req.Command, "put_file /upload.bin") {
		t.Fatalf("request: %+v", req)
	}
	// The approval screen gets the transfer, never the bytes.
	raw, _ := json.Marshal(req)
	if !strings.Contains(string(raw), `"transfer":{"direction":"put","path":"/upload.bin"`) || strings.Contains(string(raw), b64) {
		t.Fatalf("UI JSON: %s", raw)
	}
	// Approval bypass cannot be granted from a transfer.
	if r := app.ApproveCommandAndBypassAgent(id, ""); r.OK || r.Code != "transfer_no_bypass" || !r.Pending {
		t.Fatalf("bypass from transfer: %+v", r)
	}
	// An edited "command" is ignored: what runs is what was shown.
	if r := app.ApproveCommand(id, "rm -rf /"); !r.OK {
		t.Fatalf("approve: %+v", r)
	}
	if len(server.Execs()) != 0 {
		t.Fatalf("a command was executed: %v", server.Execs())
	}
	status := statusOf(t, app, id, 0)
	if status["state"] != stateSucceeded {
		t.Fatalf("status: %v", status)
	}
	if got := readRemote(t, sftpTestClient(t, server), "/upload.bin"); !bytes.Equal(got, content) {
		t.Fatalf("remote content %q", got)
	}
	final, _ := app.findRequest(id)
	if final.TransferContent != nil {
		t.Fatal("put bytes still held after the run")
	}
	// The approved risk is the transfer's risk, not classifyRisk of the
	// one-line summary.
	if final.ApprovedRisk != "High" {
		t.Fatalf("approved risk %q, want High", final.ApprovedRisk)
	}
}

func TestPutFileRefusesExistingWithoutOverwrite(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	sc := sftpTestClient(t, server)
	writeRemote(t, sc, "/exists.txt", []byte("old"))

	out, _ := callTool(t, app, "put_file", `{"host":"files","path":"/exists.txt","content":"new","agent_name":"claude"}`)
	id := out["request_id"].(string)
	if r := app.ApproveCommand(id, ""); r.OK {
		t.Fatalf("approve over an existing file succeeded: %+v", r)
	}
	status := statusOf(t, app, id, 0)
	if status["state"] != stateFailed || status["error_kind"] != "file_exists" {
		t.Fatalf("status: %v", status)
	}
	if got := string(readRemote(t, sc, "/exists.txt")); got != "old" {
		t.Fatalf("file overwritten: %q", got)
	}

	out, _ = callTool(t, app, "put_file", `{"host":"files","path":"/exists.txt","content":"new","overwrite":true,"agent_name":"claude"}`)
	id = out["request_id"].(string)
	if r := app.ApproveCommand(id, ""); !r.OK {
		t.Fatalf("approve with overwrite: %+v", r)
	}
	if got := string(readRemote(t, sc, "/exists.txt")); got != "new" {
		t.Fatalf("file not overwritten: %q", got)
	}
}

func TestGetFileReturnsContentAndSHA256(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	data := []byte("line1\nsecret-ish\x01\x02")
	writeRemote(t, sftpTestClient(t, server), "/data.bin", data)

	out, isErr := callTool(t, app, "get_file", `{"host":"files","path":"/data.bin","agent_name":"claude"}`)
	if isErr || out["state"] != statePending {
		t.Fatalf("get_file answer: %v", out)
	}
	id := out["request_id"].(string)
	if req, _ := app.findRequest(id); req.Risk != "Medium" || req.Transfer.Direction != "get" {
		t.Fatalf("request: %+v", req)
	}
	if r := app.ApproveCommand(id, ""); !r.OK {
		t.Fatalf("approve: %+v", r)
	}
	status := statusOf(t, app, id, 0)
	got, err := base64.StdEncoding.DecodeString(status["content_base64"].(string))
	if err != nil || !bytes.Equal(got, data) || status["content_available"] != true {
		t.Fatalf("content: %v (%v)", status, err)
	}
	tr := status["transfer"].(map[string]any)
	if tr["sha256"] != sha256Hex(data) || tr["size"].(float64) != float64(len(data)) {
		t.Fatalf("transfer: %v", tr)
	}
	// Without include_output the bytes are not sent.
	out, _ = callTool(t, app, "get_request_status", `{"request_ids":["`+id+`"],"include_output":false}`)
	if _, has := out["requests"].([]any)[0].(map[string]any)["content_base64"]; has {
		t.Fatal("content sent with include_output=false")
	}
	// The history (summary) never carries the bytes.
	hist, _ := callTool(t, app, "get_command_history", `{"agent_name":"claude"}`)
	if strings.Contains(mustJSON(t, hist), "content_base64") {
		t.Fatal("history carries content")
	}
	// The sha256 is stored (survives a reload from SQLite).
	if row, ok, err := app.store.loadCommandRequest(id); err != nil || !ok || row.Transfer == nil || row.Transfer.SHA256 != sha256Hex(data) {
		t.Fatalf("stored row: %+v %v %v", row, ok, err)
	}
}

func TestGetFileSizeLimit(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	writeRemote(t, sftpTestClient(t, server), "/big.bin", bytes.Repeat([]byte("x"), 2048))

	out, _ := callTool(t, app, "get_file", `{"host":"files","path":"/big.bin","max_bytes":1000,"agent_name":"claude"}`)
	id := out["request_id"].(string)
	app.ApproveCommand(id, "")
	status := statusOf(t, app, id, 0)
	if status["state"] != stateFailed || status["error_kind"] != "file_too_large" {
		t.Fatalf("status: %v", status)
	}
	if _, has := status["content_base64"]; has {
		t.Fatal("content returned for a failed get")
	}
	if !strings.Contains(status["stderr"].(string), "/big.bin is 2048 bytes") {
		t.Fatalf("stderr: %q", status["stderr"])
	}

	// max_bytes above MaxTransferKB is refused up front.
	app.mu.Lock()
	app.mcp.MaxTransferKB = 1
	app.mu.Unlock()
	if e := callToolRPC(t, app, "get_file", `{"host":"files","path":"/big.bin","max_bytes":4096,"agent_name":"claude"}`); e == nil || e.Code != -32602 {
		t.Fatalf("max_bytes over the limit: %+v", e)
	}
	// put_file over MaxTransferKB is a tool error.
	out, isErr := callTool(t, app, "put_file", mustJSON(t, map[string]any{"host": "files", "path": "/x", "content": strings.Repeat("y", 1025), "agent_name": "claude"}))
	if !isErr || out["error_kind"] != "file_too_large" {
		t.Fatalf("put over the limit: %v", out)
	}
}

func TestGetFileMissingIsTransferError(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	out, _ := callTool(t, app, "get_file", `{"host":"files","path":"/nope","agent_name":"claude"}`)
	id := out["request_id"].(string)
	app.ApproveCommand(id, "")
	status := statusOf(t, app, id, 0)
	if status["state"] != stateFailed || status["error_kind"] != "transfer" {
		t.Fatalf("status: %v", status)
	}
	if strings.Contains(status["stderr"].(string), "127.0.0.1") {
		t.Fatalf("stderr leaks the address: %q", status["stderr"])
	}
}

func TestFileTransferArgumentChecks(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	for _, args := range []string{
		`{"host":"files","path":"../etc/passwd","content":"x","agent_name":"a"}`,
		`{"host":"files","path":"/etc/../shadow","content":"x","agent_name":"a"}`,
		`{"host":"files","path":"/x","content":"x","content_base64":"eA==","agent_name":"a"}`,
		`{"host":"files","path":"/x","content_base64":"***","agent_name":"a"}`,
		`{"host":"files","path":"/x","content":"x","sha256":"00","agent_name":"a"}`,
		`{"host":"files","path":"/x","content":"x"}`,
		`{"host":"files","path":"/x","content":"x","agent_name":"a","bogus":1}`,
	} {
		if e := callToolRPC(t, app, "put_file", args); e == nil || e.Code != -32602 {
			t.Errorf("put_file %s: %+v", args, e)
		}
	}
	if e := callToolRPC(t, app, "get_file", `{"host":"files","path":"/a/../../b","agent_name":"a"}`); e == nil || e.Code != -32602 {
		t.Errorf("get_file traversal: %+v", e)
	}
	if len(app.requests) != 0 {
		t.Fatalf("refused calls queued requests: %d", len(app.requests))
	}
	out, isErr := callTool(t, app, "get_file", `{"host":"nowhere","path":"/x","agent_name":"a"}`)
	if !isErr || out["error_kind"] != "host_not_found" {
		t.Fatalf("unknown host: %v", out)
	}
}

func TestFileTransferNeverBypassesApproval(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	token := issueAgentToken(t, app, "trusted")
	if r := app.setAgentApprovalBypass("trusted", true); !r.OK {
		t.Fatalf("grant: %+v", r)
	}
	out, isErr := callToolAuth(t, app, token, "get_file", `{"host":"files","path":"/x"}`)
	if isErr || out["state"] != statePending || out["auto_executed"] != false {
		t.Fatalf("bypassed transfer: %v", out)
	}
}

func TestFileTransferIdempotentAndRejectFreesContent(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("files"))
	args := `{"host":"files","path":"/x","content":"abc","agent_name":"a","client_request_id":"k1"}`
	first, _ := callTool(t, app, "put_file", args)
	again, _ := callTool(t, app, "put_file", args)
	if again["request_id"] != first["request_id"] || again["deduplicated"] != true {
		t.Fatalf("retry: %v", again)
	}
	id := first["request_id"].(string)
	if r := app.RejectCommand(id); !r.OK {
		t.Fatalf("reject: %+v", r)
	}
	if req, _ := app.findRequest(id); req.TransferContent != nil {
		t.Fatal("rejected put still holds its bytes")
	}
}

// A put_file whose bytes were lost (restart) fails on approval with
// content_unavailable instead of writing an empty file.
func TestPutFileContentLostAfterRestart(t *testing.T) {
	dir := isolateEnv(t)
	server := newSSHTestServer(t)
	app := NewApp()
	addTrustedConnection(t, app, server.Connection("files"))
	out, _ := callTool(t, app, "put_file", `{"host":"files","path":"/lost.txt","content":"abc","agent_name":"a"}`)
	id := out["request_id"].(string)
	app.shutdown(t.Context())

	t.Setenv("SSH_GETE_CONFIG_DIR", dir)
	app2 := NewApp()
	t.Cleanup(func() { app2.shutdown(t.Context()) })
	req, ok := app2.findRequest(id)
	if !ok || req.Transfer == nil || req.Transfer.Path != "/lost.txt" || req.Status != statePending {
		t.Fatalf("reloaded: %+v %v", req, ok)
	}
	if r := app2.ApproveCommand(id, ""); r.OK {
		t.Fatalf("approve without content succeeded: %+v", r)
	}
	status := statusOf(t, app2, id, 0)
	if status["error_kind"] != "content_unavailable" {
		t.Fatalf("status: %v", status)
	}
	if _, err := sftpTestClient(t, server).Stat("/lost.txt"); err == nil {
		t.Fatal("a file was written")
	}
}

func TestExecuteCommandRedact(t *testing.T) {
	app := newTestApp(t)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("srv"))
	out, isErr := callTool(t, app, "execute_command", mustJSON(t, map[string]any{
		"host": "srv", "command": "echo url?X-Amz-Signature=cafe1234&token=s3cr3t ok", "agent_name": "a",
		"redact": []string{`X-Amz-Signature=[0-9a-f]+`, `token=([^ ]+)`},
	}))
	if isErr || out["state"] != statePending {
		t.Fatalf("queue: %v", out)
	}
	id := out["request_id"].(string)
	if r := app.ApproveCommand(id, ""); !r.OK {
		t.Fatalf("approve: %+v", r)
	}
	status := statusOf(t, app, id, 0)
	stdout := status["stdout"].(string)
	if stdout != "url?[REDACTED]&token=[REDACTED] ok\n" {
		t.Fatalf("stdout: %q", stdout)
	}
	if len(status["redact"].([]any)) != 2 {
		t.Fatalf("redact not reported: %v", status)
	}
	// Nothing unredacted is stored.
	row, _, err := app.store.loadCommandRequest(id)
	if err != nil || strings.Contains(row.Stdout, "s3cr3t") || strings.Contains(row.Stdout, "cafe1234") || len(row.Redact) != 2 {
		t.Fatalf("stored: %+v %v", row, err)
	}
	// A bad pattern is invalid params.
	if e := callToolRPC(t, app, "execute_command", `{"host":"srv","command":"echo","agent_name":"a","redact":["("]}`); e == nil || e.Code != -32602 {
		t.Fatalf("bad pattern: %+v", e)
	}
}

func TestFileTransferToolsListed(t *testing.T) {
	names := map[string]map[string]any{}
	for _, tool := range mcpTools() {
		names[tool["name"].(string)] = tool
	}
	for _, name := range []string{"put_file", "get_file"} {
		tool, ok := names[name]
		if !ok {
			t.Fatalf("%s not listed", name)
		}
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if _, ok := props["path"]; !ok {
			t.Fatalf("%s has no path", name)
		}
	}
	execProps := names["execute_command"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := execProps["redact"]; !ok {
		t.Fatal("execute_command has no redact")
	}
}

func TestMaxTransferKBSettings(t *testing.T) {
	s := sanitizeMCPSettings(MCPSettings{}, "", "", "")
	if s.MaxTransferKB != defaultMaxTransferKB {
		t.Fatalf("default: %d", s.MaxTransferKB)
	}
	s = sanitizeMCPSettings(MCPSettings{MaxTransferKB: maxMaxTransferKB * 4}, "", "", "")
	if s.MaxTransferKB != maxMaxTransferKB {
		t.Fatalf("cap: %d", s.MaxTransferKB)
	}
}

func TestConfigMaxTransferKB(t *testing.T) {
	cfg, err := parseConfig([]byte("version: 1\nmcp:\n  maxTransferKB: 4096\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := MCPSettings{MaxTransferKB: defaultMaxTransferKB}
	changed := cfg.MCP.overlay(&s, false)
	if s.MaxTransferKB != 4096 || !strings.Contains(strings.Join(changed, ","), "maxTransferKB") {
		t.Fatalf("overlay: %d %v", s.MaxTransferKB, changed)
	}
	for _, bad := range []string{"0", "1048576"} {
		cfg, err := parseConfig([]byte("version: 1\nmcp:\n  maxTransferKB: " + bad + "\n"))
		if err == nil {
			err = cfg.validate()
		}
		if err == nil {
			t.Fatalf("maxTransferKB: %s accepted", bad)
		}
	}
}

// An approval-bypassed run applies redact too.
func TestExecuteCommandRedactBypassed(t *testing.T) {
	app := newTestApp(t)
	enableBearer(t, app)
	server := newSSHTestServer(t)
	addTrustedConnection(t, app, server.Connection("srv"))
	token := issueAgentToken(t, app, "trusted")
	if r := app.setAgentApprovalBypass("trusted", true); !r.OK {
		t.Fatalf("grant: %+v", r)
	}
	app.mu.Lock()
	app.mcp.RequireApprovalWriteOp = false
	app.mu.Unlock()
	out, isErr := callToolAuth(t, app, token, "execute_command", `{"host":"srv","command":"echo password=hunter2","redact":["password=(\\S+)"]}`)
	if isErr || out["auto_executed"] != true || out["stdout"] != "password=[REDACTED]\n" {
		t.Fatalf("bypassed: %v", out)
	}
}
