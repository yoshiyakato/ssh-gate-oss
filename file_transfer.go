package main

// File transfer over SFTP (u04, docs/spec/phase9-ux.md): the MCP tools
// put_file / get_file, and execute_command's redact patterns.
//
// A transfer is a CommandRequest with Transfer set. It always goes through
// the approval queue (approval bypass never covers it), so the human sees the
// direction, the remote path, the size and the sha256 before anything moves.
// The bytes themselves live only in memory (CommandRequest.TransferContent):
// a pending put_file whose bytes were lost to a restart fails on approval
// with content_unavailable, and a get_file result is kept for the most
// recent transfers only (transferContentKeep / transferContentBudget).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pkg/sftp"
)

const (
	transferPut = "put"
	transferGet = "get"

	// defaultMaxTransferKB / maxMaxTransferKB bound MCPSettings.MaxTransferKB.
	defaultMaxTransferKB = 1024
	maxMaxTransferKB     = 100 * 1024

	maxRemotePathLen = 4096
	// maxPendingPuts bounds how many put_file bytes wait in memory.
	maxPendingPuts = 16
	// transferContentKeep / transferContentBudget bound the get_file results
	// kept in memory for get_request_status.
	transferContentKeep   = 16
	transferContentBudget = 256 << 20

	maxRedactPatterns   = 16
	maxRedactPatternLen = 256
	redactedMark        = "[REDACTED]"
)

// FileTransfer is what a put_file / get_file request moves. It is shown on
// the approval screen and stored as command_requests.transfer_json; the
// bytes are not part of it.
type FileTransfer struct {
	Direction string `json:"direction"` // put | get
	Path      string `json:"path"`
	// Size: put = the bytes to write (known when queued); get = the bytes
	// read (0 until done).
	Size int64 `json:"size"`
	// SHA256 (hex): put = of the bytes to write; get = of the bytes read.
	SHA256    string `json:"sha256,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	// MaxBytes is get_file's max_bytes (0 = MaxTransferKB).
	MaxBytes int64 `json:"maxBytes,omitempty"`
}

func encodeTransferJSON(t *FileTransfer) string {
	if t == nil {
		return ""
	}
	b, err := json.Marshal(t)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeTransferJSON(raw string) *FileTransfer {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var t FileTransfer
	if json.Unmarshal([]byte(raw), &t) != nil || t.Direction == "" {
		return nil
	}
	return &t
}

func encodeRedactJSON(patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	b, err := json.Marshal(patterns)
	if err != nil {
		return ""
	}
	return string(b)
}

func decodeRedactJSON(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var patterns []string
	if json.Unmarshal([]byte(raw), &patterns) != nil {
		return nil
	}
	return patterns
}

// ----------------------------------------------------------- path checks

// validateRemotePath refuses confusing paths (it does not confine: absolute
// paths and symlinks pass; the control is human approval of the shown path):
// ".." segments, backslashes (a Windows server would read
// "..\" as a parent), NUL and other control characters, invisible or
// reordering characters, a leading "~" (SFTP does not expand it) and a
// trailing "/". Relative paths are relative to the SFTP login directory.
func validateRemotePath(p string) error {
	if p == "" {
		return errors.New("path is required")
	}
	if len(p) > maxRemotePathLen {
		return fmt.Errorf("path must be at most %d bytes", maxRemotePathLen)
	}
	if !utf8.ValidString(p) {
		return errors.New("path must be valid UTF-8")
	}
	for _, r := range p {
		if !unicode.IsPrint(r) || invisibleRune(r) {
			return fmt.Errorf("path contains a control or invisible character (U+%04X)", r)
		}
	}
	if strings.Contains(p, `\`) {
		return errors.New(`path must not contain "\"; use "/"`)
	}
	if strings.HasPrefix(p, "~") {
		return errors.New(`path must not start with "~" (SFTP does not expand it); use an absolute path or a path relative to the login directory`)
	}
	if strings.HasSuffix(p, "/") {
		return errors.New("path must name a file, not a directory")
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." {
			return errors.New(`path must not contain ".." segments`)
		}
	}
	return nil
}

// ------------------------------------------------------------- redaction

// validateRedactPatterns checks execute_command's redact: at most
// maxRedactPatterns RE2 patterns, none empty, too long, or matching the empty
// string (that would mark every position).
func validateRedactPatterns(patterns []string) error {
	if len(patterns) > maxRedactPatterns {
		return fmt.Errorf("redact must contain at most %d patterns", maxRedactPatterns)
	}
	for i, pattern := range patterns {
		if pattern == "" {
			return fmt.Errorf("redact[%d] is empty", i)
		}
		if len(pattern) > maxRedactPatternLen {
			return fmt.Errorf("redact[%d] must be at most %d bytes", i, maxRedactPatternLen)
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("redact[%d] is not a valid regular expression: %v", i, err)
		}
		if re.MatchString("") {
			return fmt.Errorf("redact[%d] matches the empty string", i)
		}
	}
	return nil
}

// redactOutput replaces what each pattern matches with [REDACTED]. A pattern
// with a capture group replaces only the first group (so "token=(\S+)" keeps
// "token="); when that group did not take part in a match, the whole match is
// replaced. Invalid patterns (never accepted by validateRedactPatterns) are
// skipped.
func redactOutput(text string, patterns []string) string {
	if text == "" {
		return text
	}
	for _, pattern := range patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			continue
		}
		group := 0
		if re.NumSubexp() > 0 {
			group = 1
		}
		matches := re.FindAllStringSubmatchIndex(text, -1)
		if len(matches) == 0 {
			continue
		}
		var b strings.Builder
		prev := 0
		for _, m := range matches {
			start, end := m[2*group], m[2*group+1]
			if start < 0 {
				// The capture group did not take part (an alternation
				// branch without it): redact the whole match instead.
				start, end = m[0], m[1]
			}
			if start < prev || end <= start {
				continue
			}
			b.WriteString(text[prev:start])
			b.WriteString(redactedMark)
			prev = end
		}
		b.WriteString(text[prev:])
		text = b.String()
	}
	return text
}

// redactStream redacts one captured stream. When the stream was cut at
// MaxOutputKB, a secret may straddle the cut so that only its leading part
// was kept and no pattern matches it any more; the incomplete last line
// before the truncation marker is then replaced with [REDACTED] as well.
func redactStream(text string, patterns []string) string {
	if len(patterns) == 0 {
		return text
	}
	suffix := "\n" + outputTruncatedMarker
	body, truncated := strings.CutSuffix(text, suffix)
	if !truncated {
		return redactOutput(text, patterns)
	}
	head, tail := "", body
	if i := strings.LastIndexByte(body, '\n'); i >= 0 {
		head, tail = body[:i+1], body[i+1:]
	}
	head = redactOutput(head, patterns)
	if tail != "" {
		tail = redactedMark
	}
	return head + tail + suffix
}

// --------------------------------------------------------------- errors

// transferError is a file transfer failure with its error_kind
// (file_exists / file_too_large / content_unavailable / transfer). Detail is
// safe to show the agent (it names only the remote path).
type transferError struct {
	kind   string
	detail string
	err    error
}

func (e *transferError) Error() string {
	if e.err != nil {
		return e.detail + ": " + e.err.Error()
	}
	return e.detail
}

func (e *transferError) Unwrap() error { return e.err }

// --------------------------------------------------------------- MCP tools

type putFileArgs struct {
	Host            string `json:"host"`
	Path            string `json:"path"`
	Content         string `json:"content"`
	ContentBase64   string `json:"content_base64"`
	SHA256          string `json:"sha256"`
	Overwrite       bool   `json:"overwrite"`
	Reason          string `json:"reason"`
	AgentName       string `json:"agent_name"`
	ClientRequestID string `json:"client_request_id"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
}

type getFileArgs struct {
	Host            string `json:"host"`
	Path            string `json:"path"`
	MaxBytes        int64  `json:"max_bytes"`
	Reason          string `json:"reason"`
	AgentName       string `json:"agent_name"`
	ClientRequestID string `json:"client_request_id"`
	TimeoutSeconds  int    `json:"timeout_seconds"`
}

func (a *App) maxTransferBytes() int64 {
	a.mu.RLock()
	kb := a.mcp.MaxTransferKB
	a.mu.RUnlock()
	if kb <= 0 {
		kb = defaultMaxTransferKB
	}
	return int64(min(kb, maxMaxTransferKB)) * 1024
}

// transferAgent applies execute_command's agent name rules (agent token,
// N14) to a transfer. With an agent token, a different agent_name is replaced
// by the token's name with a warning, as for execute_command (u08); a
// transfer is always queued for a human anyway.
func (a *App) transferAgent(caller mcpCaller, declared string) (string, string, any, *rpcError) {
	agentName, warning := resolveTokenAgentName(caller, declared)
	if agentName == "" {
		return "", "", nil, invalidParams("agent_name is required")
	}
	if caller.Agent == "" && a.agentHasToken(agentName) {
		return "", "", toolError("unauthorized_bypass", "this agent_name has its own agent token; authenticate with that token", nil), nil
	}
	return agentName, warning, nil, nil
}

func (a *App) putFileTool(caller mcpCaller, args putFileArgs) (any, *rpcError) {
	args.Host = strings.TrimSpace(args.Host)
	args.ClientRequestID = strings.TrimSpace(args.ClientRequestID)
	if args.Host == "" {
		return nil, invalidParams("host is required")
	}
	if err := validateRemotePath(args.Path); err != nil {
		return nil, invalidParams(err.Error())
	}
	// Both empty writes an empty file.
	if args.Content != "" && args.ContentBase64 != "" {
		return nil, invalidParams("give either content or content_base64, not both")
	}
	content := []byte(args.Content)
	if args.ContentBase64 != "" {
		decoded, err := base64.StdEncoding.DecodeString(args.ContentBase64)
		if err != nil {
			return nil, invalidParams("content_base64 is not valid base64: " + err.Error())
		}
		content = decoded
	}
	if limit := a.maxTransferBytes(); int64(len(content)) > limit {
		return toolError("file_too_large", fmt.Sprintf("the file is %d bytes; the limit is %d bytes (MaxTransferKB)", len(content), limit),
			map[string]any{"max_bytes": limit}), nil
	}
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	if want := strings.ToLower(strings.TrimSpace(args.SHA256)); want != "" && want != digest {
		return nil, invalidParams(fmt.Sprintf("sha256 does not match the content (got %s)", digest))
	}
	if len(args.ClientRequestID) > maxClientRequestIDLen {
		return nil, invalidParams(fmt.Sprintf("client_request_id must be at most %d bytes", maxClientRequestIDLen))
	}
	if args.TimeoutSeconds < 0 || args.TimeoutSeconds > 3600 {
		return nil, invalidParams("timeout_seconds must be 1-3600")
	}
	agentName, warning, refused, rpcErr := a.transferAgent(caller, args.AgentName)
	if rpcErr != nil || refused != nil {
		return refused, rpcErr
	}
	transfer := &FileTransfer{Direction: transferPut, Path: args.Path, Size: int64(len(content)), SHA256: digest, Overwrite: args.Overwrite}
	result, rpcErr := a.queueTransfer(agentName, args.Host, args.Reason, args.ClientRequestID, args.TimeoutSeconds, transfer, content)
	return withToolWarning(result, warning), rpcErr
}

func (a *App) getFileTool(caller mcpCaller, args getFileArgs) (any, *rpcError) {
	args.Host = strings.TrimSpace(args.Host)
	args.ClientRequestID = strings.TrimSpace(args.ClientRequestID)
	if args.Host == "" {
		return nil, invalidParams("host is required")
	}
	if err := validateRemotePath(args.Path); err != nil {
		return nil, invalidParams(err.Error())
	}
	limit := a.maxTransferBytes()
	if args.MaxBytes < 0 || args.MaxBytes > limit {
		return nil, invalidParams(fmt.Sprintf("max_bytes must be 1-%d (MaxTransferKB)", limit))
	}
	if len(args.ClientRequestID) > maxClientRequestIDLen {
		return nil, invalidParams(fmt.Sprintf("client_request_id must be at most %d bytes", maxClientRequestIDLen))
	}
	if args.TimeoutSeconds < 0 || args.TimeoutSeconds > 3600 {
		return nil, invalidParams("timeout_seconds must be 1-3600")
	}
	agentName, warning, refused, rpcErr := a.transferAgent(caller, args.AgentName)
	if rpcErr != nil || refused != nil {
		return refused, rpcErr
	}
	transfer := &FileTransfer{Direction: transferGet, Path: args.Path, MaxBytes: args.MaxBytes}
	result, rpcErr := a.queueTransfer(agentName, args.Host, args.Reason, args.ClientRequestID, args.TimeoutSeconds, transfer, nil)
	return withToolWarning(result, warning), rpcErr
}

// transferCommand is the one-line summary stored as the request's command
// (lists, history, audit).
func transferCommand(t *FileTransfer) string {
	if t.Direction == transferPut {
		mode := "new file"
		if t.Overwrite {
			mode = "overwrite"
		}
		return fmt.Sprintf("put_file %s (%d bytes, %s, sha256 %s)", t.Path, t.Size, mode, t.SHA256)
	}
	return fmt.Sprintf("get_file %s", t.Path)
}

// transferRisk: writing a file is High, reading one Medium.
func transferRisk(t *FileTransfer) string {
	if t.Direction == transferPut {
		return "High"
	}
	return "Medium"
}

// queueTransfer queues a transfer for human approval. Approval bypass never
// applies to file transfers.
func (a *App) queueTransfer(agentName, host, reason, clientRequestID string, timeout int, transfer *FileTransfer, content []byte) (any, *rpcError) {
	unlock := func() {}
	if clientRequestID != "" {
		unlock = a.mcpRuntime.lockKey(agentName + "\x00" + clientRequestID)
	}
	defer unlock()
	if existing, ok := a.existingClientRequest(agentName, clientRequestID); ok {
		if a.isAISessionLine(existing) {
			return toolError("idempotency_conflict", "client_request_id was already used for an AI session line; use a different value", nil), nil
		}
		// A key reused for a different transfer (or for execute_command /
		// adb_*) is a mistake, not a retry (u09, as execute_command):
		// answering with the old request would let the human approve the
		// old content.
		if !a.sameTransferContent(existing, host, transfer) {
			return toolError("idempotency_conflict", "client_request_id was already used for a different request (direction, path, content, overwrite or host) within 24 hours; use a new value for a new transfer",
				map[string]any{"existing_request_id": existing.ID, "existing_connection": existing.Host, "existing_command": existing.Command}), nil
		}
		out := executeView(existing)
		out["deduplicated"] = true
		return toolResult(out, executeFailed(existing)), nil
	}
	conn, matches, ok := a.resolveConnection(host)
	if !ok {
		if len(matches) > 1 {
			return toolError("ambiguous_host", "host matches several connections; use the connection name",
				map[string]any{"candidates": matches[:min(len(matches), maxCandidates)]}), nil
		}
		return toolError("host_not_found", "host not found; use a name from list_hosts",
			map[string]any{"candidates": a.hostCandidates(host, maxCandidates)}), nil
	}
	if conn.connectionType() == "Serial" {
		return toolError("serial_not_supported", "serial connections are interactive-only; not executable via MCP", nil), nil
	}
	if conn.isADB() {
		// put_file / get_file are SFTP; an adb device has its own tools.
		return toolError("adb_not_supported", "put_file / get_file are for SSH (SFTP) connections only; for a type=adb connection use adb_push / adb_pull", nil), nil
	}
	if transfer.Direction == transferPut && a.pendingPutCount() >= maxPendingPuts {
		return toolError("server_busy", fmt.Sprintf("too many put_file requests are waiting for approval (max %d); retry later", maxPendingPuts),
			map[string]any{"retry_after_ms": busyRetryAfter.Milliseconds()}), nil
	}
	req := newCommandRequest(conn, transferCommand(transfer), reason, agentName, transferRisk(transfer), statePending)
	req.ClientRequestID = clientRequestID
	req.Transfer = transfer
	req.TransferContent = content
	setRequestTimeout(&req, timeout)
	if err := a.recordCommandRequest(req); err != nil {
		return toolError("storage", err.Error(), nil), nil
	}
	return toolResult(executeView(req), false), nil
}

// sameTransferContent reports whether a put_file / get_file retry asks for
// the same transfer as the existing request with its client_request_id: same
// direction, path, overwrite, content (sha256, put only) and connection. The
// reason, timeout and max_bytes are not compared.
func (a *App) sameTransferContent(existing CommandRequest, host string, t *FileTransfer) bool {
	e := existing.Transfer
	if e == nil || t == nil || e.Direction != t.Direction || e.Path != t.Path || e.Overwrite != t.Overwrite {
		return false
	}
	if t.Direction == transferPut && e.SHA256 != t.SHA256 {
		return false
	}
	if existing.Host == host || (existing.ConnectionID != "" && existing.ConnectionID == host) {
		return true
	}
	conn, _, ok := a.resolveConnection(host)
	return ok && conn.ID == existing.ConnectionID
}

func (a *App) pendingPutCount() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	n := 0
	for _, req := range a.requests {
		if req.Status == statePending && req.Transfer != nil && req.Transfer.Direction == transferPut && req.TransferContent != nil {
			n++
		}
	}
	return n
}

// trimTransferContent drops get_file bytes beyond the newest
// transferContentKeep results or transferContentBudget bytes, and the bytes
// of put_file requests that are no longer pending.
func (a *App) trimTransferContent() {
	a.mu.Lock()
	defer a.mu.Unlock()
	kept, total := 0, 0
	for i := range a.requests { // newest first
		req := &a.requests[i]
		if req.TransferContent == nil || req.Transfer == nil {
			continue
		}
		if req.Transfer.Direction == transferPut {
			if req.Status != statePending && req.Status != stateRunning {
				req.TransferContent = nil
			}
			continue
		}
		if kept >= transferContentKeep || total+len(req.TransferContent) > transferContentBudget {
			req.TransferContent = nil
			continue
		}
		kept++
		total += len(req.TransferContent)
	}
}

// transferView adds a transfer's details to an agent-facing view. The bytes
// of a get_file go only to get_request_status with include_output.
func transferView(out map[string]any, req CommandRequest, withContent bool) {
	if req.Transfer == nil {
		return
	}
	t := map[string]any{"direction": req.Transfer.Direction, "path": req.Transfer.Path, "size": req.Transfer.Size}
	if req.Transfer.SHA256 != "" {
		t["sha256"] = req.Transfer.SHA256
	}
	if req.Transfer.Direction == transferPut {
		t["overwrite"] = req.Transfer.Overwrite
	}
	out["transfer"] = t
	if !withContent || req.Transfer.Direction != transferGet || !requestIsFinal(req.Status) || req.ErrorKind != "" {
		return
	}
	if req.TransferContent == nil {
		out["content_available"] = false
		return
	}
	out["content_available"] = true
	out["content_base64"] = base64.StdEncoding.EncodeToString(req.TransferContent)
}

// ------------------------------------------------------------- execution

// executeRequest runs an approved request: an SFTP transfer for put_file /
// get_file, otherwise the command.
func (a *App) executeRequest(parent context.Context, conn Connection, req CommandRequest, command string, timeoutOverride int, credTimeout time.Duration) (commandResult, error) {
	if req.Transfer != nil {
		return a.executeTransfer(parent, conn, req, timeoutOverride, credTimeout)
	}
	return a.executeSSH(parent, conn, command, timeoutOverride, credTimeout)
}

// executeTransfer is executeSSH for a file transfer: the same credential,
// host key and timeout handling, then one SFTP operation.
func (a *App) executeTransfer(parent context.Context, conn Connection, req CommandRequest, timeoutOverride int, credTimeout time.Duration) (commandResult, error) {
	if conn.connectionType() == "Serial" {
		return commandResult{}, errors.New("serial connections are interactive-only")
	}
	if conn.isADB() {
		// Not reachable through put_file / get_file (refused at request
		// time); a connection edited to adb while a transfer waited.
		return commandResult{}, newADBError("adb_invalid", "put_file / get_file は SSH の接続先だけです。adb では adb_push / adb_pull を使ってください")
	}
	t := *req.Transfer
	if t.Direction == transferPut && req.TransferContent == nil {
		return commandResult{Stderr: "the file content is no longer held (ssh-gete was restarted); call put_file again"},
			&transferError{kind: "content_unavailable", detail: "put_file content unavailable"}
	}
	credCtx, credCancel := context.WithTimeout(parent, credTimeout)
	conn, err := a.resolveCredential(credCtx, conn)
	credCancel()
	if err != nil {
		return commandResult{}, a.withStopCause(parent, err)
	}
	timeout := timeoutSeconds(conn.CommandTimeout, 30)
	if timeoutOverride > 0 {
		timeout = time.Duration(min(timeoutOverride, 3600)) * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	a.mu.RLock()
	strictHostKey := a.mcp.StrictHostKey
	if conn.KeyPassphrase == "" {
		conn.KeyPassphrase = a.sshPassphrases[conn.ID]
	}
	a.mu.RUnlock()
	limit := a.maxTransferBytes()
	if t.Direction == transferGet && t.MaxBytes > 0 && t.MaxBytes < limit {
		limit = t.MaxBytes
	}

	start := time.Now()
	client, err := openSSHClientWithPolicy(ctx, conn, hostKeyPolicy{Origin: hostKeyFromMCP, Strict: strictHostKey})
	if err != nil {
		return commandResult{Duration: time.Since(start)}, a.withStopCause(parent, err)
	}
	defer client.Close()
	type outcome struct {
		res commandResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		sc, err := sftp.NewClient(client)
		if err != nil {
			done <- outcome{commandResult{Stderr: "the host does not offer the SFTP subsystem"}, &transferError{kind: "transfer", detail: "sftp", err: err}}
			return
		}
		defer sc.Close()
		if t.Direction == transferPut {
			res, err := sftpPut(sc, t, req.TransferContent)
			done <- outcome{res, err}
			return
		}
		res, err := sftpGet(sc, t.Path, limit)
		done <- outcome{res, err}
	}()
	var out outcome
	select {
	case out = <-done:
	case <-ctx.Done():
		_ = client.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		out = outcome{err: ctx.Err()}
	}
	out.res.Duration = time.Since(start)
	if out.err != nil {
		var terr *transferError
		if !errors.As(out.err, &terr) {
			return out.res, a.withStopCause(parent, out.err)
		}
		// SFTP answered: the connection itself worked.
		a.noteSSHReachable(conn.ID)
		return out.res, out.err
	}
	a.noteSSHReachable(conn.ID)
	return out.res, nil
}

func sftpFailure(path string, op string, err error) (commandResult, error) {
	detail := fmt.Sprintf("%s %s", op, path)
	return commandResult{Stderr: fmt.Sprintf("%s: %v", detail, sftpErrorText(err))}, &transferError{kind: "transfer", detail: detail, err: err}
}

// sftpErrorText is the SFTP status as text, without anything local.
func sftpErrorText(err error) string {
	var status *sftp.StatusError
	if errors.As(err, &status) {
		return status.Error()
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "no such file"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	}
	return err.Error()
}

func sftpPut(sc *sftp.Client, t FileTransfer, content []byte) (commandResult, error) {
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if t.Overwrite {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	if !t.Overwrite {
		// O_EXCL is not honoured by every server: check first as well.
		if _, err := sc.Lstat(t.Path); err == nil {
			return commandResult{Stderr: fmt.Sprintf("%s already exists; call put_file with overwrite=true to replace it", t.Path)},
				&transferError{kind: "file_exists", detail: "put_file " + t.Path + ": file exists"}
		}
	}
	f, err := sc.OpenFile(t.Path, flags)
	if err != nil {
		if !t.Overwrite {
			if _, statErr := sc.Lstat(t.Path); statErr == nil {
				return commandResult{Stderr: fmt.Sprintf("%s already exists; call put_file with overwrite=true to replace it", t.Path)},
					&transferError{kind: "file_exists", detail: "put_file " + t.Path + ": file exists", err: err}
			}
		}
		return sftpFailure(t.Path, "open", err)
	}
	if _, err := io.Copy(f, bytes.NewReader(content)); err != nil {
		_ = f.Close()
		return sftpFailure(t.Path, "write", err)
	}
	if err := f.Close(); err != nil {
		return sftpFailure(t.Path, "close", err)
	}
	return commandResult{
		Stdout: fmt.Sprintf("wrote %d bytes to %s (sha256 %s)", len(content), t.Path, t.SHA256),
		SHA256: t.SHA256,
	}, nil
}

func sftpGet(sc *sftp.Client, path string, limit int64) (commandResult, error) {
	info, err := sc.Stat(path)
	if err != nil {
		return sftpFailure(path, "stat", err)
	}
	if !info.Mode().IsRegular() {
		return commandResult{Stderr: fmt.Sprintf("%s is not a regular file", path)},
			&transferError{kind: "transfer", detail: "get_file " + path + ": not a regular file"}
	}
	tooLarge := func(size int64) (commandResult, error) {
		return commandResult{Stderr: fmt.Sprintf("%s is %d bytes or more; the limit is %d bytes (MaxTransferKB / max_bytes)", path, size, limit)},
			&transferError{kind: "file_too_large", detail: "get_file " + path + ": file too large"}
	}
	if info.Size() > limit {
		return tooLarge(info.Size())
	}
	f, err := sc.Open(path)
	if err != nil {
		return sftpFailure(path, "open", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return sftpFailure(path, "read", err)
	}
	if int64(len(data)) > limit {
		return tooLarge(int64(len(data)))
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if data == nil {
		data = []byte{}
	}
	return commandResult{
		Stdout:  fmt.Sprintf("read %d bytes from %s (sha256 %s)", len(data), path, digest),
		Content: data,
		SHA256:  digest,
	}, nil
}

// applyTransferResult records a finished transfer on the request: the bytes
// read and their sha256 (get), and drops the bytes of a put.
func applyTransferResult(r *CommandRequest, result commandResult) {
	if r.Transfer == nil {
		return
	}
	t := *r.Transfer
	if t.Direction == transferGet && result.Content != nil {
		t.Size = int64(len(result.Content))
		t.SHA256 = result.SHA256
		r.TransferContent = result.Content
	}
	if t.Direction == transferPut {
		r.TransferContent = nil
	}
	r.Transfer = &t
}

// ---------------------------------------------------------- tool schemas

func fileTransferTools(executeProps map[string]any) []map[string]any {
	str := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	common := func(props map[string]any) map[string]any {
		props["host"] = str("接続先名（list_hosts の name）。SSH の接続先だけ")
		props["path"] = map[string]any{"type": "string", "maxLength": maxRemotePathLen, "description": "接続先のファイルのパス。絶対パスか、SFTP のログインディレクトリからの相対パス（接続先の作業フォルダ workDir は使いません）。「..」・「\\」・制御文字・先頭の「~」・末尾の「/」は使えません"}
		props["reason"] = str("理由（承認者に表示されます）")
		props["agent_name"] = str("要求元エージェント名（エージェント用トークンで認証した場合は省略可。トークンの名前と違う値はトークン側の名前に置き換えて warning を返します）")
		props["client_request_id"] = map[string]any{"type": "string", "maxLength": maxClientRequestIDLen, "description": "冪等キー。同じ agent_name と値での再送は既存の request_id を返します（24時間）"}
		props["timeout_seconds"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 3600, "description": "転送のタイムアウト（省略時は接続先のコマンドタイムアウト）"}
		return props
	}
	putProps := common(map[string]any{
		"content":        str("書き込む内容（UTF-8 テキスト）。content_base64 とどちらか一方"),
		"content_base64": str("書き込む内容（base64）。バイナリはこちら"),
		"sha256":         str("内容の SHA-256（16進）。指定すると受け付け時に照合し、違えば invalid params"),
		"overwrite":      map[string]any{"type": "boolean", "description": "既存のファイルを上書きする（既定 false。false で既にあれば file_exists）"},
	})
	getProps := common(map[string]any{
		"max_bytes": map[string]any{"type": "integer", "minimum": 1, "description": "読み取る上限（バイト）。省略時と上限は設定の MaxTransferKB"},
	})
	output := map[string]any{}
	for k, v := range executeProps {
		output[k] = v
	}
	output["transfer"] = map[string]any{"type": "object", "description": "転送の内容: direction（put / get）・path・size・sha256・overwrite"}
	output["content_base64"] = str("get_file の結果（base64）。get_request_status で終了後に返します")
	output["content_available"] = map[string]any{"type": "boolean", "description": "get_file の内容をまだ保持しているか（再起動や古い結果では false。もう一度 get_file を呼んでください）"}
	output["max_bytes"] = map[string]any{"type": "integer", "description": "file_too_large のとき、上限（バイト）"}
	return []map[string]any{
		{
			"name":        "put_file",
			"title":       "ファイルを送る（SFTP）",
			"description": "SSH の接続先へ SFTP でファイルを書き込む要求を出します。必ず人間の承認キューに入り（承認省略は効きません）、承認画面にはファイル名・サイズ・方向・SHA-256 が表示されます。state=pending と request_id を返すので、結果は get_request_status で待って取得してください。大きさの上限は設定の MaxTransferKB（既定 1024 KB）で、MCP の要求ボディ上限 MaxBodyKB（base64 で約 4/3 倍になる）にも収まる必要があります。既存のファイルは overwrite=true のときだけ上書きします。base64 をコマンドに貼り込む代わりに使ってください。",
			"annotations": map[string]any{"title": "ファイルを送る（SFTP）", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true},
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           putProps,
				"required":             []string{"host", "path"},
				"additionalProperties": false,
			},
			"outputSchema": map[string]any{"type": "object", "properties": output},
		},
		{
			"name":        "get_file",
			"title":       "ファイルを受け取る（SFTP）",
			"description": "SSH の接続先のファイルを SFTP で読み取る要求を出します。必ず人間の承認キューに入ります（承認省略は効きません）。結果は get_request_status で待って取得し、終了後の content_base64 に内容（base64）、transfer.sha256 に SHA-256 が入ります。大きさの上限は設定の MaxTransferKB（既定 1024 KB）か max_bytes で、超えると file_too_large になります。内容はメモリにだけ保持するので、再起動後や古い結果では content_available=false になります。",
			"annotations": map[string]any{"title": "ファイルを受け取る（SFTP）", "readOnlyHint": true, "idempotentHint": false, "openWorldHint": true},
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           getProps,
				"required":             []string{"host", "path"},
				"additionalProperties": false,
			},
			"outputSchema": map[string]any{"type": "object", "properties": output},
		},
	}
}
