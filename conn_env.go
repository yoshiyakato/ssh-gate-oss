package main

// Per-connection working directory and environment (phase9-ux.md u10).
//
// An SSH connection may name an initial working directory (WorkDir),
// directories put in front of PATH (PathPrepend) and extra variables (Env,
// NAME=VALUE). They are set by the person who registers the connection, so
// they are not part of the agent's command and do not change its risk: they
// are written in front of every MCP command (wrapCommandForConn) and at the
// start of an AI session (exec: every line's script, shell: the init line).
// The remote login shell must be POSIX-compatible (sh / bash / zsh / dash),
// like the AI session transports already require.

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

const (
	connWorkDirMaxLen   = 1024
	connPathPrependMax  = 16
	connEnvMax          = 32
	connEnvValueMaxLen  = 4096
	connWorkDirExitCode = 201 // the same status the AI session uses for a missing cwd
)

// errAIWorkDirMissing is an AI session open whose connection WorkDir does
// not exist (or cannot be entered) on the remote side.
var errAIWorkDirMissing = errors.New("接続先の作業フォルダ（workDir）に移動できません / cannot cd to the connection's workDir")

// normalizeConnEnv trims the three fields and drops empty entries. Serial
// and adb rows never keep them (u10 is SSH only: an adb shell has no login
// shell profile of ours to prepend to).
func normalizeConnEnv(conn *Connection) {
	if !conn.hasSSH() {
		conn.WorkDir, conn.PathPrepend, conn.Env = "", []string{}, []string{}
		return
	}
	conn.WorkDir = strings.TrimSpace(conn.WorkDir)
	paths := make([]string, 0, len(conn.PathPrepend))
	for _, p := range conn.PathPrepend {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	conn.PathPrepend = paths
	env := make([]string, 0, len(conn.Env))
	for _, e := range conn.Env {
		e = strings.TrimLeft(e, " \t")
		if strings.TrimSpace(e) == "" {
			continue
		}
		if name, value, ok := strings.Cut(e, "="); ok {
			e = strings.TrimSpace(name) + "=" + value
		}
		env = append(env, e)
	}
	conn.Env = env
}

// validConnPath accepts "/abs", "~" and "~/rel" without control characters.
func validConnPath(p string) bool {
	if p == "" || len(p) > connWorkDirMaxLen || strings.ContainsAny(p, "\x00\r\n") {
		return false
	}
	return strings.HasPrefix(p, "/") || p == "~" || strings.HasPrefix(p, "~/")
}

// validateConnEnv checks normalized fields. It returns the field name and a
// message, or "" when the values are fine.
func validateConnEnv(conn Connection) (field string, message string) {
	if conn.WorkDir != "" && !validConnPath(conn.WorkDir) {
		return "workDir", "作業フォルダは / で始まる絶対パスか ~ / ~/... で書いてください（改行は使えません）"
	}
	if len(conn.PathPrepend) > connPathPrependMax {
		return "pathPrepend", fmt.Sprintf("PATH に追加するフォルダは %d 件までです", connPathPrependMax)
	}
	for _, p := range conn.PathPrepend {
		if !validConnPath(p) || strings.Contains(p, ":") {
			return "pathPrepend", fmt.Sprintf("PATH に追加するフォルダ %q は / で始まる絶対パスか ~/... で書いてください（: と改行は使えません）", p)
		}
	}
	if len(conn.Env) > connEnvMax {
		return "env", fmt.Sprintf("環境変数は %d 件までです", connEnvMax)
	}
	seen := map[string]bool{}
	for _, e := range conn.Env {
		name, value, ok := strings.Cut(e, "=")
		if !ok || !validEnvName(name) {
			return "env", fmt.Sprintf("環境変数 %q は NAME=値 の形で書いてください（NAME は英字・数字・_）", e)
		}
		if name == "PATH" {
			return "env", "PATH は「PATH に追加するフォルダ」（設定ファイルでは pathPrepend）で指定してください"
		}
		if seen[name] {
			return "env", fmt.Sprintf("環境変数 %s が重複しています", name)
		}
		seen[name] = true
		if len(value) > connEnvValueMaxLen || strings.ContainsAny(value, "\x00\r\n") {
			return "env", fmt.Sprintf("環境変数 %s の値に改行は使えません（%d バイトまで）", name, connEnvValueMaxLen)
		}
	}
	return "", ""
}

// connShellWord is p as one POSIX shell word: ~ becomes "$HOME", the rest is
// single-quoted.
func connShellWord(p string) string {
	switch {
	case p == "~":
		return `"$HOME"`
	case strings.HasPrefix(p, "~/"):
		if rest := p[2:]; rest != "" {
			return `"$HOME"/` + aiShQuote(rest)
		}
		return `"$HOME"/`
	}
	return aiShQuote(p)
}

// connEnvNames are the names Env sets, sorted.
func connEnvNames(conn Connection) []string {
	names := make([]string, 0, len(conn.Env))
	for _, e := range conn.Env {
		if name, _, ok := strings.Cut(e, "="); ok && validEnvName(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return slices.Compact(names)
}

// connEnvStatements are the export statements for PathPrepend and Env, one
// per element, without separators. Invalid entries (which saving refuses)
// are skipped rather than written.
func connEnvStatements(conn Connection) []string {
	if !conn.hasSSH() {
		return nil
	}
	var out []string
	var words []string
	for _, p := range conn.PathPrepend {
		if validConnPath(p) && !strings.Contains(p, ":") {
			words = append(words, connShellWord(p))
		}
	}
	if len(words) > 0 {
		out = append(out, "export PATH="+strings.Join(words, ":")+`:"$PATH"`)
	}
	values := map[string]string{}
	for _, e := range conn.Env {
		name, value, ok := strings.Cut(e, "=")
		if !ok || !validEnvName(name) || name == "PATH" || strings.ContainsAny(value, "\x00\r\n") {
			continue
		}
		values[name] = value
	}
	for _, name := range connEnvNames(conn) {
		if value, ok := values[name]; ok {
			out = append(out, "export "+name+"="+aiShQuote(value))
		}
	}
	return out
}

// connWorkDirOf is WorkDir when it is usable, else "".
func connWorkDirOf(conn Connection) string {
	if !conn.hasSSH() || !validConnPath(conn.WorkDir) {
		return ""
	}
	return conn.WorkDir
}

// wrapCommandForConn puts the connection's cd and exports in front of an MCP
// command. A connection without them runs the command unchanged. A WorkDir
// that cannot be entered stops the script with status 201 before the
// command runs, so the command never runs in another directory.
func wrapCommandForConn(conn Connection, command string) string {
	dir := connWorkDirOf(conn)
	exports := connEnvStatements(conn)
	if dir == "" && len(exports) == 0 {
		return command
	}
	var b strings.Builder
	if dir != "" {
		fmt.Fprintf(&b, "cd -- %s || { echo 'ssh-gete: 接続先の作業フォルダ（workDir）に移動できないため実行しませんでした' >&2; exit %d; }\n",
			connShellWord(dir), connWorkDirExitCode)
	}
	for _, s := range exports {
		b.WriteString(s + "\n")
	}
	b.WriteString(command)
	return b.String()
}

// connAIExecPrelude is what an exec-mode AI session writes before the
// gateway's own cwd and overlay on every line: the connection's exports.
func connAIExecPrelude(conn Connection) string {
	var b strings.Builder
	for _, s := range connEnvStatements(conn) {
		b.WriteString(s + "\n")
	}
	return b.String()
}

// connAIExecProbe is the stdin of the exec transport's first channel: the
// connection's exports and cd, then pwd -P (the session's initial cwd).
func connAIExecProbe(conn Connection) string {
	var b strings.Builder
	b.WriteString(connAIExecPrelude(conn))
	if dir := connWorkDirOf(conn); dir != "" {
		fmt.Fprintf(&b, "cd -- %s 2>/dev/null || exit %d\n", connShellWord(dir), connWorkDirExitCode)
	}
	b.WriteString("pwd -P\n")
	return b.String()
}

// connAIShellPrelude is one PTY line prefix for a shell-mode AI session
// ("" when nothing is set). A WorkDir that cannot be entered leaves the
// shell where it started; the agent sees it with pwd.
func connAIShellPrelude(conn Connection) string {
	var parts []string
	if dir := connWorkDirOf(conn); dir != "" {
		parts = append(parts, "cd -- "+connShellWord(dir)+" 2>/dev/null")
	}
	parts = append(parts, connEnvStatements(conn)...)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + "; "
}
