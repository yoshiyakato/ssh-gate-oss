package main

// token_ux.go — u01 (docs/spec/phase9-ux.md): the parts that make a token
// rotation and a failed connection understandable.
//
//   - A rotated token (the shared Bearer or an agent token) keeps working for
//     a short grace (MCPSettings.TokenGraceMinutes, default 10 minutes) so
//     the agent's config can be swapped without a hard cut. Only hashes of
//     old tokens are kept, and only in memory.
//   - A 401 from the MCP listener says why: no header, a malformed header,
//     a rotated or revoked token, or a token this listener does not know
//     (often one meant for another ssh-gete on another port).
//   - Agent tokens issued by `ssh-gete --issue-agent-token` (another process
//     on the same database) are picked up by the running instance through
//     SQLite's data_version, without a restart.
//   - The command lines the settings page shows to print a token on this
//     machine (cliPath, dataDir, hostOS).
//
// Token values never reach a log line: only reason codes are logged.

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// defaultTokenGraceMinutes is how long a replaced token keeps working.
	defaultTokenGraceMinutes = 10
	// maxTokenGraceMinutes caps the setting (one day).
	maxTokenGraceMinutes = 24 * 60
	// retiredTokenMemory is how long a replaced or revoked token is
	// remembered to explain a 401; retiredTokenMax caps the entries.
	retiredTokenMemory = 7 * 24 * time.Hour
	retiredTokenMax    = 256
)

// Reasons of a 401 (the error.data.reason of the response).
const (
	authMissing   = "missing_token"
	authMalformed = "malformed_header"
	authRotated   = "token_rotated"
	authRevoked   = "token_revoked"
	authMismatch  = "token_mismatch"
)

// graceToken is a replaced token that is still accepted until Until.
type graceToken struct {
	Hash  string
	Until time.Time
}

// retiredToken records why a token hash stopped working.
type retiredToken struct {
	Reason string // authRotated or authRevoked
	At     time.Time
}

// tokenUX is the App's state for this file, guarded by a.mu.
type tokenUX struct {
	sharedGrace graceToken
	agentGrace  map[string]graceToken // agent name -> its previous token
	retired     map[string]retiredToken
	// dataVersion is SQLite's PRAGMA data_version when the agent tokens were
	// last read from the store; it changes only when another connection
	// (another process) writes the database.
	dataVersion    int64
	dataVersionSet bool
}

func normalizeTokenGraceMinutes(v int) int {
	if v < 0 {
		return defaultTokenGraceMinutes
	}
	return min(v, maxTokenGraceMinutes)
}

func (a *App) tokenGraceLocked() time.Duration {
	return time.Duration(normalizeTokenGraceMinutes(a.mcp.TokenGraceMinutes)) * time.Minute
}

// rememberRetiredLocked records hash as retired for reason. Callers hold a.mu.
func (a *App) rememberRetiredLocked(hash, reason string, now time.Time) {
	if hash == "" {
		return
	}
	if a.tokenUX.retired == nil {
		a.tokenUX.retired = map[string]retiredToken{}
	}
	for h, r := range a.tokenUX.retired {
		if now.Sub(r.At) > retiredTokenMemory {
			delete(a.tokenUX.retired, h)
		}
	}
	if len(a.tokenUX.retired) >= retiredTokenMax {
		oldest, oldestAt := "", now
		for h, r := range a.tokenUX.retired {
			if r.At.Before(oldestAt) {
				oldest, oldestAt = h, r.At
			}
		}
		delete(a.tokenUX.retired, oldest)
	}
	a.tokenUX.retired[hash] = retiredToken{Reason: reason, At: now}
}

// retireSharedTokenLocked is called when the shared Bearer changes from old
// to next: old stays valid for the grace period. Callers hold a.mu.
func (a *App) retireSharedTokenLocked(old, next string) {
	old = strings.TrimSpace(old)
	if old == "" || old == strings.TrimSpace(next) {
		return
	}
	now := a.clock()
	hash := hashAgentToken(old)
	a.rememberRetiredLocked(hash, authRotated, now)
	if grace := a.tokenGraceLocked(); grace > 0 {
		a.tokenUX.sharedGrace = graceToken{Hash: hash, Until: now.Add(grace)}
	} else {
		a.tokenUX.sharedGrace = graceToken{}
	}
}

// retireAgentTokenLocked records that agentName's token with oldHash was
// replaced (revoked=false: it keeps working for the grace period) or
// revoked (it stops at once). Callers hold a.mu.
func (a *App) retireAgentTokenLocked(agentName, oldHash string, revoked bool) {
	if oldHash == "" {
		return
	}
	now := a.clock()
	if a.tokenUX.agentGrace == nil {
		a.tokenUX.agentGrace = map[string]graceToken{}
	}
	if revoked {
		a.rememberRetiredLocked(oldHash, authRevoked, now)
		delete(a.tokenUX.agentGrace, agentName)
		return
	}
	a.rememberRetiredLocked(oldHash, authRotated, now)
	if grace := a.tokenGraceLocked(); grace > 0 {
		a.tokenUX.agentGrace[agentName] = graceToken{Hash: oldHash, Until: now.Add(grace)}
	} else {
		delete(a.tokenUX.agentGrace, agentName)
	}
}

// sharedGraceMatches reports whether presented is the previous shared Bearer
// and its grace has not ended.
func (a *App) sharedGraceMatches(presented string) bool {
	presented = strings.TrimSpace(presented)
	if presented == "" {
		return false
	}
	want := []byte(hashAgentToken(presented))
	a.mu.RLock()
	g := a.tokenUX.sharedGrace
	a.mu.RUnlock()
	if g.Hash == "" || !a.clock().Before(g.Until) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(g.Hash), want) == 1
}

// agentGraceLookup resolves a presented token to an agent whose previous
// token it is, while that grace lasts. Callers hold a.mu (read).
func (a *App) agentGraceLookupLocked(hash string) (string, bool) {
	now := a.clock()
	found := ""
	for name, g := range a.tokenUX.agentGrace {
		if now.Before(g.Until) && subtle.ConstantTimeCompare([]byte(g.Hash), []byte(hash)) == 1 {
			found = name
		}
	}
	return found, found != ""
}

// sharedTokenGraceUntil is when the previous shared Bearer stops working
// (zero when none is in grace). Callers hold a.mu.
func (a *App) sharedTokenGraceUntilLocked() time.Time {
	g := a.tokenUX.sharedGrace
	if g.Hash == "" || !a.clock().Before(g.Until) {
		return time.Time{}
	}
	return g.Until
}

// ---------------------------------------------------------------- store sync

// dataVersion is SQLite's PRAGMA data_version of the store's connection.
func (s *Store) dataVersion() (int64, error) {
	var v int64
	err := s.db.QueryRow(`PRAGMA data_version`).Scan(&v)
	return v, err
}

// markAgentTokensSynced records the data_version the in-memory agent tokens
// were loaded at (NewApp).
func (a *App) markAgentTokensSynced(store *Store) {
	if store == nil {
		return
	}
	if v, err := store.dataVersion(); err == nil {
		a.tokenUX.dataVersion, a.tokenUX.dataVersionSet = v, true
	}
}

// syncExternalAgentTokens reloads the agent tokens when another process
// (`ssh-gete --issue-agent-token`) wrote the database since the last load.
// This instance's own writes go through its one connection and do not move
// data_version, so the common path is a single cheap PRAGMA.
func (a *App) syncExternalAgentTokens() {
	store := a.store
	if store == nil {
		return
	}
	v, err := store.dataVersion()
	if err != nil {
		return
	}
	a.mu.RLock()
	same := a.tokenUX.dataVersionSet && a.tokenUX.dataVersion == v
	first := !a.tokenUX.dataVersionSet
	a.mu.RUnlock()
	if same {
		return
	}
	if first {
		a.mu.Lock()
		a.tokenUX.dataVersion, a.tokenUX.dataVersionSet = v, true
		a.mu.Unlock()
		return
	}
	tokens, err := store.loadAgentTokens()
	if err != nil {
		log.Printf("reload agent tokens: %v", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokenUX.dataVersion, a.tokenUX.dataVersionSet = v, true
	fresh := make(map[string]AgentToken, len(tokens))
	for _, t := range tokens {
		fresh[t.AgentName] = t
	}
	for name, old := range a.agentTokens {
		next, ok := fresh[name]
		switch {
		case !ok:
			a.retireAgentTokenLocked(name, old.TokenHash, true)
		case next.TokenHash != old.TokenHash:
			a.retireAgentTokenLocked(name, old.TokenHash, false)
		}
	}
	a.agentTokens = fresh
}

// ---------------------------------------------------------------- 401

// mcpAuthFailure explains why authenticateMCP refused r. It only classifies
// what the caller sent; it never says whether the value is some other kind
// of credential (an admin token, for example).
func (a *App) mcpAuthFailure(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if strings.TrimSpace(header) == "" {
		return authMissing
	}
	presented, found := strings.CutPrefix(header, "Bearer ")
	presented = strings.TrimSpace(presented)
	if !found || presented == "" {
		return authMalformed
	}
	hash := hashAgentToken(presented)
	a.mu.RLock()
	retired, ok := a.tokenUX.retired[hash]
	a.mu.RUnlock()
	if ok {
		return retired.Reason
	}
	return authMismatch
}

// mcpAuthMessage is the Japanese explanation of reason for the 401 body.
func mcpAuthMessage(reason string, settings MCPSettings) string {
	where := fmt.Sprintf("この ssh-gete はポート %d の %s で待ち受けています", settings.Port, settings.MCPPath)
	switch reason {
	case authMissing:
		return "Authorization ヘッダがありません。Bearer 認証が有効です。--header \"Authorization: Bearer <トークン>\" を付けてください"
	case authMalformed:
		return "Authorization ヘッダの形が違います。\"Bearer <トークン>\" の形にしてください"
	case authRotated:
		return "このトークンは作り直されたため失効しました（作り直し後の猶予も過ぎています）。新しいトークンに差し替えてください"
	case authRevoked:
		return "このエージェントトークンは失効させられています。新しいトークンを発行してください"
	default:
		return "トークンが一致しません。考えられる原因: (1) 別の ssh-gete（別のポートや別の端末）のトークンを使っている（" + where + "）、(2) トークンを作り直す前の古い値、(3) 貼り間違い"
	}
}

// writeMCPUnauthorized is the 401 of the MCP and audit endpoints with the
// reason in error.data. Only the reason code is logged, never the token.
func (a *App) writeMCPUnauthorized(w http.ResponseWriter, r *http.Request, settings MCPSettings) {
	reason := a.mcpAuthFailure(r)
	message := mcpAuthMessage(reason, settings)
	log.Printf("mcp: 401 %s from %s %s", reason, remoteHostForLog(r), settings.MCPPath)
	// RFC 6750 3.1: no error code when the request carried no credentials.
	if reason == authMissing {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ssh-gete"`)
	} else {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ssh-gete", error="invalid_token", error_description="`+reason+`"`)
	}
	resp := rpcErrorResponse(nil, -32001, "unauthorized: "+message)
	resp.Error.Data = map[string]any{
		"reason":   reason,
		"port":     settings.Port,
		"mcp_path": settings.MCPPath,
		"hint":     "共有トークンは ssh-gete が動いている端末で `ssh-gete --print-mcp-token` を実行すると今の値を確かめられます（作り直しはしません）。エージェントトークンは `ssh-gete --issue-agent-token <名前>` で作り直して新しい値を表示できます（確かめるだけのコマンドではありません。前の値は作り直し後の猶予の間だけ使え、その後は使えなくなります）。接続 URL のポートが設定画面の「待受ポート」と同じかも確かめてください",
	}
	writeJSON(w, http.StatusUnauthorized, resp)
}

func remoteHostForLog(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return host
}

// ---------------------------------------------------------------- CLI hints

// fillTokenCLIHints adds what the settings page needs to show the command
// lines that print a token on this machine. Derived, never persisted.
func (a *App) fillTokenCLIHintsLocked(settings *MCPSettings) {
	settings.HostOS = runtime.GOOS
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		settings.CLIPath = exe
	}
	if a.dbPath != "" {
		settings.DataDir = filepath.Dir(a.dbPath)
	}
	settings.Headless = a.headless
	if until := a.sharedTokenGraceUntilLocked(); !until.IsZero() {
		settings.PrevTokenUntil = until.Format(time.RFC3339)
	}
}

// ---------------------------------------------------------------- CLI

// printMCPTokenCommand is `--print-mcp-token`: the shared Bearer that MCP
// clients present. SSH_GETE_TOKEN wins, as it does in the server. The
// database is opened read-only, so it works while ssh-gete runs.
func printMCPTokenCommand(out, errOut io.Writer, dbPath string) int {
	if env := strings.TrimSpace(os.Getenv("SSH_GETE_TOKEN")); env != "" {
		fmt.Fprintln(errOut, "ssh-gete: 環境変数 SSH_GETE_TOKEN の値を表示します")
		fmt.Fprintln(out, env)
		return exitOK
	}
	store, err := openStoreReadOnly(dbPath)
	if err != nil {
		fmt.Fprintf(errOut, "ssh-gete: データベースを開けません: %v\n", err)
		return exitRuntime
	}
	if store == nil {
		fmt.Fprintf(errOut, "ssh-gete: データベース %s がありません。--data-dir を確かめてください\n", dbPath)
		return exitRuntime
	}
	defer store.Close()
	_, token, loaded, err := store.loadMCPSettings(dbPath)
	if err != nil {
		fmt.Fprintf(errOut, "ssh-gete: MCP 設定を読めません: %v\n", err)
		return exitRuntime
	}
	if !loaded || strings.TrimSpace(token) == "" {
		fmt.Fprintln(errOut, "ssh-gete: 共有トークンはまだ発行されていません。設定画面の「トークンを発行してBearerを有効化」で発行してください")
		return exitRuntime
	}
	fmt.Fprintln(out, token)
	return exitOK
}

// openStoreForTokenWrite opens an existing database for the one write of
// --issue-agent-token. It takes no instance lock and runs no migration, so
// it works next to a running ssh-gete (which picks the row up through
// syncExternalAgentTokens).
func openStoreForTokenWrite(path string) (*Store, error) {
	if !fileExists(path) {
		return nil, fmt.Errorf("データベース %s がありません。一度 ssh-gete を起動するか、--data-dir を確かめてください", path)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'agent_tokens'`).Scan(&n); err != nil {
		_ = db.Close()
		return nil, err
	}
	if n == 0 {
		_ = db.Close()
		return nil, errors.New("このデータベースはエージェントトークンに対応していません。新しい版の ssh-gete を一度起動してください")
	}
	return &Store{db: db, path: path}, nil
}

// issueAgentTokenCommand is `--issue-agent-token NAME`: issues (or
// re-issues) NAME's token and prints it once. A re-issue keeps the old row's
// bypass flag; a new token starts without bypass (grant it on screen).
func issueAgentTokenCommand(out, errOut io.Writer, dbPath, agentName string) int {
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		fmt.Fprintln(errOut, "ssh-gete: --issue-agent-token にはエージェント名が要ります")
		return exitUsage
	}
	store, err := openStoreForTokenWrite(dbPath)
	if err != nil {
		fmt.Fprintf(errOut, "ssh-gete: %v\n", err)
		return exitRuntime
	}
	defer store.Close()
	bypass, reissue := false, false
	tokens, err := store.loadAgentTokens()
	if err != nil {
		fmt.Fprintf(errOut, "ssh-gete: エージェントトークンを読めません: %v\n", err)
		return exitRuntime
	}
	for _, t := range tokens {
		if t.AgentName == agentName {
			bypass, reissue = t.Bypass, true
		}
	}
	secret, token, err := newAgentToken(agentName, bypass)
	if err != nil {
		fmt.Fprintf(errOut, "ssh-gete: %v\n", err)
		return exitRuntime
	}
	if err := store.saveAgentToken(token); err != nil {
		fmt.Fprintf(errOut, "ssh-gete: %s のトークンを保存できません: %v\n", agentName, err)
		return exitRuntime
	}
	if reissue {
		fmt.Fprintf(errOut, "ssh-gete: %s のトークンを作り直しました（前のトークンは起動中の ssh-gete で猶予の間だけ使えます）\n", agentName)
	} else {
		fmt.Fprintf(errOut, "ssh-gete: %s のトークンを発行しました（この表示限り・保存されるのはハッシュだけ）\n", agentName)
	}
	fmt.Fprintln(out, secret)
	return exitOK
}
