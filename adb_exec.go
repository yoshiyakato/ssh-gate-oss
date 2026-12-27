package main

// adb connections (docs/spec/phase8-adb.md): an Android device attached to
// the PC that runs ssh-gate (USB, or adb over TCP/IP) is operated through the
// local adb executable. Every operation is a command string in the ordinary
// approval queue: a plain command runs as `adb -s <serial> shell <command>`,
// and the file / package operations are "#adb ..." directives (§5.2) that the
// human sees and may edit like any other command.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// adbSchemaVersion is the user_version that added the adb columns (§4).
const adbSchemaVersion = 6

const (
	// adbMaxLocalFileBytes bounds an APK / push source read from a path on
	// this PC.
	adbMaxLocalFileBytes = 256 << 20
	// adbMaxUploadBytes bounds content_base64 after decoding. The MCP body
	// limit (mcp.maxBodyKB, default 256 KiB) is usually the smaller one.
	adbMaxUploadBytes = 64 << 20
	// adbMaxArtifactBytes bounds a pulled file or a screenshot kept on this
	// PC.
	adbMaxArtifactBytes = 32 << 20
	// adbMaxInlineBytes bounds the bytes returned base64 in one tool result.
	adbMaxInlineBytes = 8 << 20
	// logcat -d -t N.
	adbDefaultLogcatLines = 500
	adbMaxLogcatLines     = 5000
	// Artifacts and uploads older than this are removed by the next write.
	adbFileTTL = 24 * time.Hour
	// adbProbeTimeout bounds `adb devices` / `adb connect` before a run.
	adbProbeTimeout = 15 * time.Second
	// adbDirective starts a gate-side adb operation (§5.2). '#' starts a
	// comment in sh, so no real shell command is ever read as one.
	adbDirective = "#adb"
)

// adbErrorKinds are the error_kind values specific to adb (§8).
var adbErrorKinds = []string{
	"adb_not_found", "adb_device_not_found", "adb_device_ambiguous", "adb_unauthorized",
	"adb_offline", "adb_invalid", "adb_too_large", "adb_local_io", "adb_bad_output",
}

// adbError is a failure before or around an adb run, with its error_kind.
type adbError struct {
	kind string
	msg  string
}

func (e *adbError) Error() string { return e.msg }

func newADBError(kind string, format string, args ...any) *adbError {
	return &adbError{kind: kind, msg: fmt.Sprintf(format, args...)}
}

func adbErrorKind(err error) string {
	var ae *adbError
	if errors.As(err, &ae) {
		return ae.kind
	}
	return ""
}

// adbAgentErrorMessage is the fixed text an agent sees for an adb error kind
// (agentStderr replaces the local detail, which may name paths on this PC).
func adbAgentErrorMessage(kind string) string {
	switch kind {
	case "adb_not_found":
		return "the adb executable was not found on the gate PC; ask the human to install Android platform-tools or set adbPath (see list_hosts adb.found)"
	case "adb_device_not_found":
		return "the Android device of this connection is not attached (adb devices does not list it); ask the human to connect it by USB"
	case "adb_device_ambiguous":
		return "several Android devices are attached and this connection is not bound to a device serial; ask the human to set adbSerial (adb_devices lists them)"
	case "adb_unauthorized":
		return "the device has not authorized this PC; ask the human to accept the 'Allow USB debugging' prompt on the device"
	case "adb_offline":
		return "the device is offline; ask the human to reconnect it"
	case "adb_invalid":
		return "the adb operation is invalid (bad #adb directive, path or package name)"
	case "adb_too_large":
		return "the file exceeds the size limit of ssh-gate"
	case "adb_local_io":
		return "a file on the gate PC could not be read or written"
	case "adb_bad_output":
		return "adb returned unexpected output"
	}
	return ""
}

// adbExitError is a non-zero exit of the adb command (for shell: of the
// remote command). Like *ssh.ExitError it is a result, not an exec failure.
type adbExitError struct{ code int }

func (e *adbExitError) Error() string { return fmt.Sprintf("adb: exit status %d", e.code) }

// ---- configuration --------------------------------------------------------

// adbValidationError is a SaveConnection refusal with the field to mark.
type adbValidationError struct {
	code, field, message string
}

var (
	adbSerialPattern  = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)
	adbPackagePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`)
	adbFilterPattern  = regexp.MustCompile(`^([A-Za-z0-9_.\-]{1,64}|\*):[VDIWEFS]$`)
	adbUploadPattern  = regexp.MustCompile(`^upload:[0-9a-f]{64}$`)
	adbRequestIDChars = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// normalizeADBTransport trims the wireless address and drops a "tcp:"
// prefix ("" = USB).
func normalizeADBTransport(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 4 && strings.EqualFold(s[:4], "tcp:") {
		s = strings.TrimSpace(s[4:])
	}
	return s
}

func validateADBConnection(conn Connection) *adbValidationError {
	if conn.AdbSerial != "" && !adbSerialPattern.MatchString(conn.AdbSerial) {
		return &adbValidationError{"invalid_adb", "adbSerial", "端末のシリアルに使えない文字が含まれています（空白・制御文字は不可、128 文字まで）"}
	}
	if t := conn.AdbTransport; t != "" {
		host, port, err := net.SplitHostPort(t)
		p, perr := strconv.Atoi(port)
		if err != nil || host == "" || perr != nil || !validPort(p) || strings.ContainsAny(host, " \t/") {
			return &adbValidationError{"invalid_adb", "adbTransport", "無線 adb の接続先は ホスト:ポート で書いてください（例: 192.168.1.20:5555）"}
		}
	}
	if strings.ContainsFunc(conn.AdbPath, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return &adbValidationError{"invalid_adb", "adbPath", "adb のパスに制御文字が含まれています"}
	}
	return nil
}

// adbBoundSerial is the serial a connection is bound to: adbSerial, else the
// wireless address, else "" (the single attached device, §5.1).
func adbBoundSerial(conn Connection) string {
	if conn.AdbSerial != "" {
		return conn.AdbSerial
	}
	return conn.AdbTransport
}

// adbTargetFingerprint is targetFingerprint for adb (§5.1).
func adbTargetFingerprint(conn Connection) string {
	if s := adbBoundSerial(conn); s != "" {
		return "adb:" + s
	}
	return "adb:auto"
}

// adbTargetLabel is the sidebar label of an adb connection.
func adbTargetLabel(conn Connection) string {
	label := "adb " + adbBoundSerial(conn)
	if adbBoundSerial(conn) == "" {
		label = "adb（自動: 1 台のとき）"
	}
	if conn.AdbTransport != "" && conn.AdbSerial != "" && conn.AdbSerial != conn.AdbTransport {
		label += " via " + conn.AdbTransport
	}
	return label
}

// ---- locating adb ----------------------------------------------------------

// adbBinary is where the adb executable was found (or not).
type adbBinary struct {
	Path   string   `json:"path"`
	Source string   `json:"source"`
	Found  bool     `json:"found"`
	Tried  []string `json:"tried,omitempty"`
}

type adbCandidate struct{ source, path string }

// adbLookPath and adbCandidates are replaced by tests.
var adbLookPath = exec.LookPath

// adbCandidates are the well-known install locations tried after PATH, in
// order. GUI apps on macOS do not inherit the login shell's PATH, so
// Homebrew and the Android Studio SDK are listed explicitly (§3.2).
var adbCandidates = func() []adbCandidate {
	exe := "adb"
	if runtime.GOOS == "windows" {
		exe = "adb.exe"
	}
	var out []adbCandidate
	for _, env := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if dir := strings.TrimSpace(os.Getenv(env)); dir != "" {
			out = append(out, adbCandidate{env, filepath.Join(dir, "platform-tools", exe)})
		}
	}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		out = append(out,
			adbCandidate{"homebrew", "/opt/homebrew/bin/adb"},
			adbCandidate{"usr-local", "/usr/local/bin/adb"})
		if home != "" {
			out = append(out, adbCandidate{"android-sdk", filepath.Join(home, "Library", "Android", "sdk", "platform-tools", "adb")})
		}
	case "windows":
		if dir := os.Getenv("LOCALAPPDATA"); dir != "" {
			out = append(out, adbCandidate{"android-sdk", filepath.Join(dir, "Android", "Sdk", "platform-tools", exe)})
		}
	default:
		out = append(out, adbCandidate{"usr-local", "/usr/local/bin/adb"}, adbCandidate{"usr-bin", "/usr/bin/adb"})
		if home != "" {
			out = append(out, adbCandidate{"android-sdk", filepath.Join(home, "Android", "Sdk", "platform-tools", "adb")})
		}
	}
	return out
}

// resolveADBBinary finds adb: the configured path (no fallback when set),
// then PATH, then adbCandidates.
func resolveADBBinary(configured string) adbBinary {
	configured = strings.TrimSpace(configured)
	if configured != "" {
		p := configured
		if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		if !strings.ContainsAny(p, `/\`) {
			if found, err := adbLookPath(p); err == nil {
				return adbBinary{Path: found, Source: "config", Found: true}
			}
			return adbBinary{Source: "config", Tried: []string{p}}
		}
		if executableFile(p) {
			return adbBinary{Path: p, Source: "config", Found: true}
		}
		return adbBinary{Source: "config", Tried: []string{p}}
	}
	tried := []string{"PATH"}
	if found, err := adbLookPath("adb"); err == nil {
		return adbBinary{Path: found, Source: "PATH", Found: true}
	}
	for _, c := range adbCandidates() {
		tried = append(tried, c.path)
		if executableFile(c.path) {
			return adbBinary{Path: c.path, Source: c.source, Found: true}
		}
	}
	return adbBinary{Tried: tried}
}

func executableFile(p string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	return runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0
}

func (b adbBinary) notFound() error {
	if b.Source == "config" {
		return newADBError("adb_not_found", "設定された adb（%s）が見つからないか実行できません", strings.Join(b.Tried, ", "))
	}
	return newADBError("adb_not_found", "adb が見つかりません（探した場所: %s）。Android platform-tools を入れるか、接続先の adbPath を設定してください", strings.Join(b.Tried, ", "))
}

// ---- running adb -----------------------------------------------------------

// limitBuffer keeps at most max bytes and remembers whether more came.
type limitBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (b *limitBuffer) Write(p []byte) (int, error) {
	room := b.max - b.buf.Len()
	if room < len(p) {
		b.overflow = true
		if room > 0 {
			b.buf.Write(p[:room])
		}
		return len(p), nil
	}
	b.buf.Write(p)
	return len(p), nil
}

// adbRun is one finished adb invocation.
type adbRun struct {
	stdout   []byte
	stderr   string
	overflow bool
	code     int
}

// runADB runs bin with args. A non-zero exit is reported in code, not err;
// err is a start failure or ctx's end.
func runADB(ctx context.Context, bin string, stdoutCap int, args ...string) (adbRun, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	stdout := &limitBuffer{max: stdoutCap}
	stderr := &limitBuffer{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Stdin = nil
	// The first adb call may start the adb server, which can keep our pipes
	// open: do not wait for it after adb itself exited.
	cmd.WaitDelay = 2 * time.Second
	hideADBWindow(cmd)
	err := cmd.Run()
	run := adbRun{stdout: stdout.buf.Bytes(), stderr: stderr.buf.String(), overflow: stdout.overflow}
	if ctx.Err() != nil {
		return run, ctx.Err()
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		run.code = exitErr.ExitCode()
	case errors.Is(err, exec.ErrWaitDelay):
	default:
		return run, newADBError("adb_local_io", "adb を起動できません（%s）: %v", bin, err)
	}
	return run, nil
}

// adbDevice is one line of `adb devices -l`.
type adbDevice struct {
	Serial      string `json:"serial"`
	State       string `json:"state"`
	Model       string `json:"model,omitempty"`
	Product     string `json:"product,omitempty"`
	Device      string `json:"device,omitempty"`
	TransportID string `json:"transportId,omitempty"`
	USB         string `json:"usb,omitempty"`
}

func parseADBDevices(out string) []adbDevice {
	var devices []adbDevice
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") || strings.HasPrefix(line, "adb ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		d := adbDevice{Serial: fields[0], State: fields[1]}
		rest := fields[2:]
		// "no permissions (...)" / "unauthorized" carry free text after the state.
		if d.State == "no" && len(rest) > 0 && rest[0] == "permissions" {
			d.State = "no permissions"
		}
		for _, f := range rest {
			key, value, ok := strings.Cut(f, ":")
			if !ok {
				continue
			}
			switch key {
			case "model":
				d.Model = value
			case "product":
				d.Product = value
			case "device":
				d.Device = value
			case "transport_id":
				d.TransportID = value
			case "usb":
				d.USB = value
			}
		}
		devices = append(devices, d)
	}
	return devices
}

// listADBDevices runs `adb devices -l`.
func listADBDevices(ctx context.Context, bin string) ([]adbDevice, error) {
	run, err := runADB(ctx, bin, 1<<20, "devices", "-l")
	if err != nil {
		return nil, err
	}
	if run.code != 0 {
		return nil, newADBError("adb_bad_output", "adb devices が失敗しました（exit %d）: %s", run.code, strings.TrimSpace(run.stderr))
	}
	return parseADBDevices(string(run.stdout)), nil
}

// adbTarget is a resolved run target: the adb binary and the serial every
// command is sent to with -s.
type adbTarget struct {
	bin    adbBinary
	serial string
	device adbDevice
}

// resolveADBTarget finds adb and the device of conn (§5.1). Commands always
// carry -s <serial>; with no serial configured exactly one attached device
// is accepted, never "whichever adb picks".
func resolveADBTarget(ctx context.Context, conn Connection) (adbTarget, error) {
	bin := resolveADBBinary(conn.AdbPath)
	if !bin.Found {
		return adbTarget{bin: bin}, bin.notFound()
	}
	probe, cancel := context.WithTimeout(ctx, adbProbeTimeout)
	defer cancel()
	devices, err := listADBDevices(probe, bin.Path)
	if err != nil {
		return adbTarget{bin: bin}, err
	}
	want := adbBoundSerial(conn)
	if addr := conn.AdbTransport; addr != "" && !slices.ContainsFunc(devices, func(d adbDevice) bool { return d.Serial == addr && d.State == "device" }) {
		// adb over TCP/IP: (re)connect, then look again.
		run, err := runADB(probe, bin.Path, 64<<10, "connect", addr)
		if err != nil {
			return adbTarget{bin: bin}, err
		}
		if out := strings.ToLower(string(run.stdout)); run.code != 0 || !(strings.Contains(out, "connected to") || strings.Contains(out, "already connected")) {
			return adbTarget{bin: bin}, newADBError("adb_device_not_found", "adb connect %s に失敗しました: %s", addr, strings.TrimSpace(string(run.stdout)+" "+run.stderr))
		}
		if devices, err = listADBDevices(probe, bin.Path); err != nil {
			return adbTarget{bin: bin}, err
		}
	}
	if want != "" {
		for _, d := range devices {
			if d.Serial != want {
				continue
			}
			if err := adbStateError(d); err != nil {
				return adbTarget{bin: bin}, err
			}
			return adbTarget{bin: bin, serial: d.Serial, device: d}, nil
		}
		return adbTarget{bin: bin}, newADBError("adb_device_not_found", "端末 %s が接続されていません（adb devices に出ません）", want)
	}
	var ready, others []adbDevice
	for _, d := range devices {
		if d.State == "device" {
			ready = append(ready, d)
		} else {
			others = append(others, d)
		}
	}
	switch {
	case len(ready) == 1 && len(others) == 0:
		return adbTarget{bin: bin, serial: ready[0].Serial, device: ready[0]}, nil
	case len(ready)+len(others) > 1:
		names := make([]string, 0, len(devices))
		for _, d := range devices {
			names = append(names, adbDeviceName(d))
		}
		return adbTarget{bin: bin}, newADBError("adb_device_ambiguous",
			"端末が複数接続されています（%s）。接続先に端末のシリアル（adbSerial）を設定してください", strings.Join(names, ", "))
	case len(others) == 1:
		return adbTarget{bin: bin}, adbStateError(others[0])
	}
	return adbTarget{bin: bin}, newADBError("adb_device_not_found", "Android 端末が接続されていません（adb devices が空です）")
}

func adbDeviceName(d adbDevice) string {
	name := d.Serial
	if d.Model != "" {
		name += " " + d.Model
	}
	if d.State != "device" {
		name += " [" + d.State + "]"
	}
	return name
}

func adbStateError(d adbDevice) error {
	switch d.State {
	case "device":
		return nil
	case "unauthorized":
		return newADBError("adb_unauthorized", "端末 %s がこの PC を許可していません。端末に出ている「USB デバッグを許可しますか？」で許可してください", d.Serial)
	case "offline":
		return newADBError("adb_offline", "端末 %s がオフラインです。USB を挿し直してください", d.Serial)
	}
	return newADBError("adb_offline", "端末 %s は使える状態ではありません（%s）", d.Serial, d.State)
}

// ---- directives (§5.2) -----------------------------------------------------

// adbOp is a parsed "#adb ..." directive.
type adbOp struct {
	kind    string   // install | uninstall | push | pull | screencap | logcat
	flags   []string // install: -r -d -g -t; uninstall: -k
	src     string   // install / push: local path or upload:<sha256>
	remote  string   // push / pull
	pkg     string   // uninstall
	lines   int      // logcat
	filters []string // logcat filterspecs
}

func isADBDirective(command string) bool {
	c := strings.TrimSpace(command)
	return c == adbDirective || strings.HasPrefix(c, adbDirective+" ") || strings.HasPrefix(c, adbDirective+"\t")
}

// splitADBWords splits on blanks; "double quotes" keep blanks inside a word
// (Windows paths). There are no escapes: a '"' cannot be part of a word.
func splitADBWords(s string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord, quoted := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
			inWord = true
		case (r == ' ' || r == '\t') && !quoted:
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		case r < 0x20 || r == 0x7f:
			return nil, errors.New("制御文字は使えません")
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quoted {
		return nil, errors.New(`" が閉じていません`)
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}

func quoteADBWord(w string) string {
	if w == "" || strings.ContainsAny(w, " \t") {
		return `"` + w + `"`
	}
	return w
}

func validRemotePath(p string) bool {
	if !strings.HasPrefix(p, "/") || len(p) > 1024 {
		return false
	}
	return !strings.ContainsFunc(p, func(r rune) bool {
		return r < 0x20 || r == 0x7f || r == '\'' || r == '"' || r == '\\' || r == '`' || r == '$'
	})
}

func validLocalSource(src string, apk bool) error {
	if adbUploadPattern.MatchString(src) {
		return nil
	}
	if strings.HasPrefix(src, "upload:") {
		return errors.New("upload: の後には SHA-256（16 進 64 桁）を書きます")
	}
	if !filepath.IsAbs(src) {
		return fmt.Errorf("ゲート PC 上のファイルは絶対パスで書いてください（%s）", src)
	}
	if apk && !strings.EqualFold(filepath.Ext(src), ".apk") {
		return fmt.Errorf("adb install に渡せるのは .apk です（%s）", src)
	}
	return nil
}

func parseADBDirective(command string) (adbOp, error) {
	words, err := splitADBWords(strings.TrimSpace(command))
	if err != nil {
		return adbOp{}, err
	}
	if len(words) < 2 || words[0] != adbDirective {
		return adbOp{}, errors.New("#adb の後に操作（install / uninstall / push / pull / screencap / logcat）が必要です")
	}
	op := adbOp{kind: words[1]}
	args := words[2:]
	takeFlags := func(allowed ...string) {
		for len(args) > 0 && strings.HasPrefix(args[0], "-") && slices.Contains(allowed, args[0]) {
			if !slices.Contains(op.flags, args[0]) {
				op.flags = append(op.flags, args[0])
			}
			args = args[1:]
		}
	}
	switch op.kind {
	case "install":
		takeFlags("-r", "-d", "-g", "-t")
		if len(args) != 1 {
			return op, errors.New("#adb install [-r] [-d] [-g] [-t] <APK のパス | upload:<sha256>>")
		}
		op.src = args[0]
		if err := validLocalSource(op.src, true); err != nil {
			return op, err
		}
	case "uninstall":
		takeFlags("-k")
		if len(args) != 1 || !adbPackagePattern.MatchString(args[0]) {
			return op, errors.New("#adb uninstall [-k] <パッケージ名>（例: com.example.app）")
		}
		op.pkg = args[0]
	case "push":
		if len(args) != 2 {
			return op, errors.New("#adb push <ゲート PC のパス | upload:<sha256>> <端末のパス>")
		}
		op.src, op.remote = args[0], args[1]
		if err := validLocalSource(op.src, false); err != nil {
			return op, err
		}
		if !validRemotePath(op.remote) {
			return op, fmt.Errorf("端末のパスは / で始め、' \" \\ ` $ と制御文字を含めないでください（%s）", op.remote)
		}
	case "pull":
		if len(args) != 1 || !validRemotePath(args[0]) || strings.HasSuffix(args[0], "/") {
			return op, errors.New("#adb pull <端末のファイルの絶対パス>")
		}
		op.remote = args[0]
	case "screencap":
		if len(args) != 0 {
			return op, errors.New("#adb screencap は引数を取りません")
		}
	case "logcat":
		op.lines = adbDefaultLogcatLines
		if len(args) >= 2 && args[0] == "-t" {
			n, err := strconv.Atoi(args[1])
			if err != nil || n < 1 || n > adbMaxLogcatLines {
				return op, fmt.Errorf("-t は 1〜%d です", adbMaxLogcatLines)
			}
			op.lines = n
			args = args[2:]
		}
		for _, f := range args {
			if !adbFilterPattern.MatchString(f) {
				return op, fmt.Errorf("logcat のフィルタは タグ:優先度 の形です（例: ActivityManager:I *:S）（%s）", f)
			}
		}
		op.filters = args
	default:
		return op, fmt.Errorf("未対応の #adb 操作です: %s", op.kind)
	}
	return op, nil
}

// String is the canonical directive, as the tools queue it.
func (op adbOp) String() string {
	words := []string{adbDirective, op.kind}
	words = append(words, op.flags...)
	switch op.kind {
	case "install":
		words = append(words, quoteADBWord(op.src))
	case "uninstall":
		words = append(words, op.pkg)
	case "push":
		words = append(words, quoteADBWord(op.src), quoteADBWord(op.remote))
	case "pull":
		words = append(words, quoteADBWord(op.remote))
	case "logcat":
		words = append(words, "-t", strconv.Itoa(op.lines))
		words = append(words, op.filters...)
	}
	return strings.Join(words, " ")
}

// ---- risk (§6) -------------------------------------------------------------

// classifyRiskFor classifies command for the connection it runs on.
func classifyRiskFor(conn Connection, command string) string {
	if conn.isADB() {
		return classifyADBRisk(command)
	}
	return classifyRisk(command)
}

// commandUsesSudoFor is commandUsesSudo for the connection it runs on.
func commandUsesSudoFor(conn Connection, command string) bool {
	if !conn.isADB() {
		return commandUsesSudo(command)
	}
	if isADBDirective(command) {
		_, err := parseADBDirective(command)
		return err != nil
	}
	a := analyzeADBCommand(command)
	return a.usesSudo || a.risk == "High"
}

func classifyADBRisk(command string) string {
	if !isADBDirective(command) {
		return analyzeADBCommand(command).risk
	}
	op, err := parseADBDirective(command)
	if err != nil {
		return "High"
	}
	switch op.kind {
	case "install", "uninstall":
		return "High"
	case "push":
		// A path on the gate PC could send any local file to the device
		// (and back with pull): never approval-bypassable.
		if adbUploadPattern.MatchString(op.src) {
			return "Medium"
		}
		return "High"
	}
	return "Low" // pull, screencap, logcat
}

// analyzeADBCommand is analyzeCommand with the Android rules applied to each
// segment first (§6.2). Opaque lines stay High.
// The u03 single-quote reading is not applied here: any quote on an adb
// shell line is still High, as in phase8-adb.md §6.
func analyzeADBCommand(command string) commandAnalysis {
	command = strings.TrimSpace(command)
	if command == "" {
		return highAnalysis("空のコマンド")
	}
	if why := opaqueReason(command); why != "" {
		return highAnalysis(why + "（type=adb では引用符も High）")
	}
	result := commandAnalysis{risk: "Low"}
	for _, segment := range splitSegments(command) {
		result.merge(analyzeADBSegment(segment))
	}
	return result
}

// analyzeADBSegment is analyzeSegment with the Android rules applied to the
// command that actually runs: leading VAR=value and every wrapper the generic
// analyzer knows (env, nice, timeout, nohup, xargs, command, stdbuf, time,
// sudo, ...) are peeled first, and toybox / busybox applets and run-as are
// looked through (final audit: a wrapper in front of pm uninstall made it
// Medium, which approval bypass and connection auto-approval let through).
func analyzeADBSegment(words []string) commandAnalysis {
	return analyzeSegmentWith(words, androidSegmentRule, androidLaterHigh, analyzeADBCommand)
}

// androidLaterNames are the Android tools the later-word fallback checks
// (laterHighCommand): `foo pm uninstall x` is High whatever foo is.
var androidLaterNames = map[string]bool{
	"pm": true, "svc": true, "wipe": true, "recovery": true, "vdc": true, "sm": true, "am": true, "setprop": true, "cmd": true,
}

func androidLaterHigh(name string, args []string) (high bool, known bool) {
	if !androidLaterNames[name] {
		return false, false
	}
	// androidSegmentRule does not recurse for these names.
	a, ok := androidSegmentRule(name, args)
	return ok && a.risk == "High", true
}

// adbMultiCallTools run their first operand as the command (toybox ls,
// busybox rm ...).
var adbMultiCallTools = map[string]bool{"toybox": true, "busybox": true, "toolbox": true}

func androidSegmentRule(name string, args []string) (commandAnalysis, bool) {
	switch {
	case adbMultiCallTools[name]:
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			// toybox alone lists applets; options (--list, --install ...)
			// are not read: leave them to the generic rules (busybox is an
			// interpreter there, so High).
			return commandAnalysis{}, false
		}
		inner := analyzeADBSegment(args)
		out := commandAnalysis{risk: "Low"}
		out.note(name + " " + reasonName(path.Base(args[0])) + " は " + reasonName(path.Base(args[0])) + " として判定")
		out.merge(inner)
		return out, true
	case name == "run-as":
		return analyzeRunAs(args), true
	case name == "cmd":
		// cmd <service> ...: cmd package = pm, cmd activity = am.
		rest := args
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			rest = rest[1:] // cmd -w ...
		}
		if len(rest) > 0 {
			switch rest[0] {
			case "package":
				return androidCommandAnalysis("pm", rest[1:])
			case "activity":
				return androidCommandAnalysis("am", rest[1:])
			case "power":
				// cmd power reboot / shutdown = svc power reboot (High).
				if hasArg(rest[1:], "reboot", "shutdown") {
					return commandAnalysis{risk: "High", reasons: []string{"Android の cmd power reboot / shutdown は High（adb の規則）"}}, true
				}
			}
		}
	}
	return androidCommandAnalysis(name, args)
}

func androidCommandAnalysis(name string, args []string) (commandAnalysis, bool) {
	risk, ok := androidCommandRisk(name, args)
	if !ok {
		return commandAnalysis{}, false
	}
	return commandAnalysis{risk: risk, reasons: []string{fmt.Sprintf("Android の %s は %s（adb の規則）", reasonName(name), risk)}}, true
}

// analyzeRunAs reads `run-as [--user N] <package> <command...>`: the inner
// command runs with the app's permissions, so it is classified like any
// other line and the result is at least Medium. Without a command run-as
// starts a shell, and unknown options cannot be read: both are High.
func analyzeRunAs(args []string) commandAnalysis {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch {
		case args[0] == "--user" && len(args) > 1 && isNumber(args[1]):
			args = args[2:]
		case strings.HasPrefix(args[0], "--user=") && isNumber(strings.TrimPrefix(args[0], "--user=")):
			args = args[1:]
		default:
			return highAnalysis("run-as のオプションを読み取れない")
		}
	}
	if len(args) < 2 {
		return highAnalysis("run-as にコマンドが無い（アプリの権限でシェルを開く）")
	}
	out := commandAnalysis{risk: "Medium"}
	out.note("run-as 経由でアプリの権限で実行")
	out.merge(analyzeADBSegment(args[1:]))
	return out
}

// adbRiskReasons explains classifyADBRisk(command) for risk_reasons and the
// approval screen (u03 x adb).
func adbRiskReasons(command string) []string {
	if !isADBDirective(command) {
		reasons := analyzeADBCommand(command).reasons
		if reasons == nil {
			reasons = []string{}
		}
		return reasons
	}
	op, err := parseADBDirective(command)
	if err != nil {
		return []string{"#adb の指定を読めない（High）"}
	}
	switch op.kind {
	case "install":
		return []string{"adb install は端末へのアプリのインストール（常に High）"}
	case "uninstall":
		return []string{"adb uninstall は端末のアプリの削除（常に High）"}
	case "push":
		if adbUploadPattern.MatchString(op.src) {
			return []string{"adb push は送られた内容を端末へ書き込む（Medium）"}
		}
		return []string{"adb push のゲート PC 上のパス指定はゲート PC のファイルを持ち出せる（High）"}
	case "pull":
		return []string{"adb pull は端末のファイルの読み取り（Low）"}
	case "screencap":
		return []string{"adb screencap は画面の取得（Low）"}
	case "logcat":
		return []string{"adb logcat -d はログの読み取り（Low）"}
	}
	return []string{}
}

// adbTransferDirective reports an adb directive that moves a file or an app
// onto the device (install / push). Like put_file / get_file (u04) these are
// never covered by a connection auto-approval (u03).
func adbTransferDirective(conn Connection, command string) bool {
	if !conn.isADB() || !isADBDirective(command) {
		return false
	}
	op, err := parseADBDirective(command)
	return err != nil || op.kind == "install" || op.kind == "push"
}

// adbAlwaysHumanDirective reports an adb directive no approval bypass may
// run, forced (High) grants included: install, uninstall, push from a path
// on the gate PC, and a directive that cannot be parsed (phase8-adb.md §6.1).
// A push of sent bytes (upload:<sha256>) is Medium and follows the normal
// bypass rules.
func adbAlwaysHumanDirective(conn Connection, command string) bool {
	if !conn.isADB() || !isADBDirective(command) {
		return false
	}
	op, err := parseADBDirective(command)
	if err != nil {
		return true
	}
	switch op.kind {
	case "install", "uninstall":
		return true
	case "push":
		return !adbUploadPattern.MatchString(op.src)
	}
	return false
}

// adbUploadDirective reports an install / push directive whose source is
// bytes the agent sent (upload:<sha256>). Those bytes are kept for
// adbFileTTL only, so such a request waits at most that long for approval
// and is not resubmittable (u05 x adb, like put_file).
func adbUploadDirective(conn Connection, command string) bool {
	if !conn.isADB() || !isADBDirective(command) {
		return false
	}
	op, err := parseADBDirective(command)
	return err == nil && (op.kind == "install" || op.kind == "push") && adbUploadPattern.MatchString(op.src)
}

// androidCommandRisk knows the Android tools; ok=false falls back to the
// generic rules (ls, cat, rm, reboot, ...).
func androidCommandRisk(name string, args []string) (string, bool) {
	first := firstOperand(args)
	switch name {
	case "getprop":
		return "Low", true
	case "setprop", "input", "monkey", "screenrecord", "uiautomator", "ime", "cmd":
		if name == "setprop" && first == "sys.powerctl" {
			return "High", true // reboot / shutdown, like svc power reboot
		}
		if name == "cmd" && len(args) > 0 && args[0] == "package" {
			return androidCommandRisk("pm", args[1:])
		}
		return "Medium", true
	case "dumpsys":
		if dumpsysChangesState(args) {
			return "Medium", true
		}
		return "Low", true
	case "pm":
		switch first {
		case "list", "path", "dump", "has-feature", "list-features":
			return "Low", true
		case "uninstall", "clear", "reset-permissions", "trim-caches":
			return "High", true
		}
		return "Medium", true
	case "am":
		for _, a := range args {
			// Factory reset, and reboot / shutdown like svc power reboot.
			if strings.Contains(a, "MASTER_CLEAR") || strings.Contains(a, "FACTORY_RESET") || strings.Contains(a, "REBOOT") ||
				strings.Contains(a, "ACTION_SHUTDOWN") || strings.Contains(a, "REQUEST_SHUTDOWN") {
				return "High", true
			}
		}
		return "Medium", true
	case "settings":
		switch first {
		case "get", "list":
			return "Low", true
		}
		return "Medium", true
	case "svc":
		if hasArg(args, "reboot", "shutdown") {
			return "High", true
		}
		return "Medium", true
	case "wm":
		ops := nonOptions(args)
		if len(ops) == 1 && (ops[0] == "size" || ops[0] == "density") {
			return "Low", true
		}
		return "Medium", true
	case "logcat":
		if hasShortFlag(args, 'c') || hasShortFlag(args, 'f') || hasShortFlag(args, 'G') || hasShortFlag(args, 'P') ||
			hasArg(args, "--clear", "--file", "--buffer-size", "--prune", "--rotate-count", "--rotate-kbytes") {
			return "Medium", true
		}
		if hasShortFlag(args, 'd') || hasArg(args, "--dump") {
			return "Low", true
		}
		// Without -d logcat streams until the timeout.
		return "Medium", true
	case "screencap":
		if len(nonOptions(args)) > 0 {
			return "Medium", true // writes a file on the device
		}
		return "Low", true
	case "content":
		if first == "query" {
			return "Low", true
		}
		return "Medium", true
	case "wipe", "recovery", "vdc":
		return "High", true
	case "sm":
		if hasArg(args, "format", "partition", "forget") {
			return "High", true
		}
		return "Medium", true
	}
	return "", false
}

// dumpsysStateServices take subcommands that change the device (dumpsys
// deviceidle whitelist +pkg / force-idle / step, dumpsys battery set /
// unplug / reset ...): any argument after these service names is Medium.
var dumpsysStateServices = map[string]bool{
	"deviceidle": true, "battery": true, "jobscheduler": true, "usagestats": true, "power": true,
	"netpolicy": true,
}

// dumpsysStateWords change state whatever the service.
var dumpsysStateWords = []string{
	"set", "reset", "unplug", "force-idle", "unforce", "force-inactive", "force-active", "enable", "disable",
	"clear", "step", "whitelist", "tempwhitelist", "except-idle-whitelist", "sys-whitelist", "set-inactive",
	"set-standby-bucket", "run", "cancel", "timeout", "monitor-battery", "--reset", "--enable", "--disable",
	"--write", "reset-stats",
}

func dumpsysChangesState(args []string) bool {
	if hasArg(args, dumpsysStateWords...) {
		return true
	}
	for _, a := range args {
		if strings.HasPrefix(a, "+") {
			return true // whitelist +pkg style
		}
	}
	ops := nonOptions(args)
	return len(ops) > 1 && dumpsysStateServices[ops[0]]
}

// ---- execution (§5) --------------------------------------------------------

type execRequestIDKey struct{}

// withExecRequestID tells executeSSH which request it runs, so adb artifacts
// can be stored under the request ID.
func withExecRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, execRequestIDKey{}, id)
}

func execRequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(execRequestIDKey{}).(string)
	return id
}

// executeADB is executeSSH for an adb connection.
func (a *App) executeADB(parent context.Context, conn Connection, command string, timeoutOverride int) (commandResult, error) {
	timeout := timeoutSeconds(conn.CommandTimeout, 30)
	if timeoutOverride > 0 {
		timeout = time.Duration(min(timeoutOverride, 3600)) * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	a.mu.RLock()
	outputCap := a.mcp.MaxOutputKB * 1024
	a.mu.RUnlock()
	if outputCap <= 0 {
		outputCap = defaultOutputCap
	}
	start := time.Now()
	res, err := a.runADBCommand(ctx, conn, command, outputCap)
	res.Duration = time.Since(start)
	if err != nil && !isExitError(err) {
		return res, a.withStopCause(parent, err)
	}
	return res, err
}

// adbOutcome turns a finished adb run into the request's result.
func adbOutcome(run adbRun, outputCap int) (commandResult, error) {
	stdout := string(run.stdout)
	if run.overflow || len(stdout) > outputCap {
		if len(stdout) > outputCap {
			stdout = stdout[:outputCap]
		}
		stdout += "\n" + outputTruncatedMarker
	}
	code := run.code
	res := commandResult{Stdout: stdout, Stderr: run.stderr, ExitCode: &code}
	if code != 0 {
		return res, &adbExitError{code: code}
	}
	return res, nil
}

func (a *App) runADBCommand(ctx context.Context, conn Connection, command string, outputCap int) (commandResult, error) {
	var op adbOp
	directive := isADBDirective(command)
	if directive {
		var err error
		if op, err = parseADBDirective(command); err != nil {
			return commandResult{}, newADBError("adb_invalid", "#adb の指定が不正です: %v", err)
		}
	}
	target, err := resolveADBTarget(ctx, conn)
	if err != nil {
		return commandResult{}, err
	}
	bin, s := target.bin.Path, target.serial
	if !directive {
		run, err := runADB(ctx, bin, outputCap+1, "-s", s, "shell", command)
		if err != nil {
			return commandResult{}, err
		}
		return adbOutcome(run, outputCap)
	}
	switch op.kind {
	case "install", "push":
		local, err := adbLocalSource(op.src)
		if err != nil {
			return commandResult{}, err
		}
		args := []string{"-s", s, op.kind}
		args = append(args, op.flags...)
		args = append(args, local)
		if op.kind == "push" {
			args = append(args, op.remote)
		}
		run, err := runADB(ctx, bin, outputCap+1, args...)
		if err != nil {
			return commandResult{}, err
		}
		return adbOutcome(run, outputCap)
	case "uninstall":
		args := append([]string{"-s", s, "uninstall"}, op.flags...)
		run, err := runADB(ctx, bin, outputCap+1, append(args, op.pkg)...)
		if err != nil {
			return commandResult{}, err
		}
		return adbOutcome(run, outputCap)
	case "logcat":
		args := append([]string{"-s", s, "logcat", "-d", "-t", strconv.Itoa(op.lines)}, op.filters...)
		run, err := runADB(ctx, bin, outputCap+1, args...)
		if err != nil {
			return commandResult{}, err
		}
		return adbOutcome(run, outputCap)
	case "screencap":
		run, err := runADB(ctx, bin, adbMaxArtifactBytes, "-s", s, "exec-out", "screencap", "-p")
		if err != nil {
			return commandResult{}, err
		}
		if run.code != 0 {
			return adbOutcome(adbRun{stderr: run.stderr, code: run.code}, outputCap)
		}
		if run.overflow {
			return commandResult{}, newADBError("adb_too_large", "スクリーンショットが上限 %d バイトを超えました", adbMaxArtifactBytes)
		}
		if !bytes.HasPrefix(run.stdout, []byte("\x89PNG\r\n\x1a\n")) {
			return commandResult{}, newADBError("adb_bad_output", "screencap の出力が PNG ではありません（%d バイト）", len(run.stdout))
		}
		return a.saveADBArtifact(ctx, "screencap.png", run.stdout)
	case "pull":
		return a.adbPull(ctx, bin, s, op.remote, outputCap)
	}
	return commandResult{}, newADBError("adb_invalid", "未対応の #adb 操作です: %s", op.kind)
}

// adbPull checks the remote file's type and size first, so a directory or
// a file over the limit is never copied (§7).
func (a *App) adbPull(ctx context.Context, bin, serial, remote string, outputCap int) (commandResult, error) {
	stat, err := runADB(ctx, bin, 4096, "-s", serial, "shell", "stat -c %s:%F '"+remote+"'")
	if err != nil {
		return commandResult{}, err
	}
	if stat.code != 0 {
		return adbOutcome(stat, outputCap)
	}
	sizeText, kind, _ := strings.Cut(strings.TrimSpace(string(stat.stdout)), ":")
	size, perr := strconv.ParseInt(sizeText, 10, 64)
	if perr != nil {
		return commandResult{}, newADBError("adb_bad_output", "端末の stat の出力を読めません: %q", strings.TrimSpace(string(stat.stdout)))
	}
	if !strings.Contains(kind, "regular") {
		return commandResult{}, newADBError("adb_invalid", "%s は通常のファイルではありません（%s）", remote, kind)
	}
	if size > adbMaxArtifactBytes {
		return commandResult{}, newADBError("adb_too_large", "%s は %d バイトで、上限 %d バイトを超えています", remote, size, adbMaxArtifactBytes)
	}
	dir, err := a.adbArtifactDir(ctx)
	if err != nil {
		return commandResult{}, err
	}
	name := adbSafeName(path.Base(remote))
	local := filepath.Join(dir, name)
	run, err := runADB(ctx, bin, outputCap+1, "-s", serial, "pull", remote, local)
	if err != nil {
		_ = os.RemoveAll(dir)
		return commandResult{}, err
	}
	if run.code != 0 {
		_ = os.RemoveAll(dir)
		return adbOutcome(run, outputCap)
	}
	data, err := readCapped(local, adbMaxArtifactBytes)
	if err != nil {
		_ = os.RemoveAll(dir)
		return commandResult{}, err
	}
	return adbArtifactResult(name, data), nil
}

// adbSafeName keeps a pulled file's base name usable on every OS.
func adbSafeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, ". ")
	if name == "" {
		name = "pulled"
	}
	if len(name) > 120 {
		name = name[:120]
	}
	return name
}

func readCapped(p string, max int64) ([]byte, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, newADBError("adb_local_io", "%s を読めません: %v", p, err)
	}
	if !info.Mode().IsRegular() {
		return nil, newADBError("adb_invalid", "%s は通常のファイルではありません", p)
	}
	if info.Size() > max {
		return nil, newADBError("adb_too_large", "%s は %d バイトで、上限 %d バイトを超えています", p, info.Size(), max)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, newADBError("adb_local_io", "%s を読めません: %v", p, err)
	}
	return data, nil
}

// adbLocalSource resolves an install / push source to a file on this PC.
func adbLocalSource(src string) (string, error) {
	if adbUploadPattern.MatchString(src) {
		p := filepath.Join(adbUploadDir(), strings.TrimPrefix(src, "upload:")+".apk")
		if _, err := os.Stat(p); err != nil {
			return "", newADBError("adb_invalid", "%s は見つかりません（期限切れの可能性があります。送り直してください）", src)
		}
		return p, nil
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", newADBError("adb_local_io", "%s を読めません: %v", src, err)
	}
	if !info.Mode().IsRegular() {
		return "", newADBError("adb_invalid", "%s は通常のファイルではありません", src)
	}
	if info.Size() > adbMaxLocalFileBytes {
		return "", newADBError("adb_too_large", "%s は %d バイトで、上限 %d バイトを超えています", src, info.Size(), adbMaxLocalFileBytes)
	}
	return src, nil
}

// ---- artifacts and uploads (§7) -------------------------------------------

func adbArtifactRoot() string { return filepath.Join(appConfigDir(), "adb-artifacts") }
func adbUploadDir() string    { return filepath.Join(appConfigDir(), "adb-uploads") }

// adbArtifactDir is the (new, empty) directory of the running request.
func (a *App) adbArtifactDir(ctx context.Context) (string, error) {
	if appConfigDir() == "" {
		return "", newADBError("adb_local_io", "データディレクトリがありません")
	}
	id := execRequestIDFrom(ctx)
	if !adbRequestIDChars.MatchString(id) {
		id = "adhoc-" + requestIDNonce()
	}
	root := adbArtifactRoot()
	sweepOld(root, adbFileTTL)
	dir := filepath.Join(root, id)
	if err := os.RemoveAll(dir); err != nil {
		return "", newADBError("adb_local_io", "%s を作れません: %v", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", newADBError("adb_local_io", "%s を作れません: %v", dir, err)
	}
	return dir, nil
}

func (a *App) saveADBArtifact(ctx context.Context, name string, data []byte) (commandResult, error) {
	dir, err := a.adbArtifactDir(ctx)
	if err != nil {
		return commandResult{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return commandResult{}, newADBError("adb_local_io", "%s を保存できません: %v", name, err)
	}
	return adbArtifactResult(name, data), nil
}

func adbArtifactResult(name string, data []byte) commandResult {
	sum := sha256.Sum256(data)
	code := 0
	return commandResult{
		Stdout: fmt.Sprintf("artifact: %s\nsize: %d\nsha256: %s\n取得: adb_fetch_artifact に request_id を渡してください（%s 保存）\n",
			name, len(data), hex.EncodeToString(sum[:]), adbFileTTL),
		ExitCode: &code,
	}
}

// adbArtifact is a stored pull / screencap result.
type adbArtifact struct {
	Name   string
	Data   []byte
	SHA256 string
	MIME   string
}

// loadADBArtifact reads the artifact of request id; ok=false when there is
// none (other operation, expired, or deleted).
func loadADBArtifact(id string) (adbArtifact, bool, error) {
	if !adbRequestIDChars.MatchString(id) || appConfigDir() == "" {
		return adbArtifact{}, false, nil
	}
	dir := filepath.Join(adbArtifactRoot(), id)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].Type().IsRegular() {
		return adbArtifact{}, false, nil
	}
	name := entries[0].Name()
	data, err := readCapped(filepath.Join(dir, name), adbMaxArtifactBytes)
	if err != nil {
		return adbArtifact{}, false, err
	}
	sum := sha256.Sum256(data)
	mime := "application/octet-stream"
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		mime = "image/png"
	case strings.HasSuffix(strings.ToLower(name), ".txt"), strings.HasSuffix(strings.ToLower(name), ".log"):
		mime = "text/plain"
	}
	return adbArtifact{Name: name, Data: data, SHA256: hex.EncodeToString(sum[:]), MIME: mime}, true, nil
}

// storeADBUpload keeps uploaded bytes under their SHA-256 and returns the
// "upload:<sha256>" source for a directive. The file name ends in .apk
// because adb install refuses other names; push does not care.
func storeADBUpload(data []byte) (string, error) {
	if len(data) == 0 {
		return "", newADBError("adb_invalid", "送られたファイルが空です")
	}
	if len(data) > adbMaxUploadBytes {
		return "", newADBError("adb_too_large", "送られたファイルは %d バイトで、上限 %d バイトを超えています", len(data), adbMaxUploadBytes)
	}
	if appConfigDir() == "" {
		return "", newADBError("adb_local_io", "データディレクトリがありません")
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	dir := adbUploadDir()
	sweepOld(dir, adbFileTTL)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", newADBError("adb_local_io", "%s を作れません: %v", dir, err)
	}
	final := filepath.Join(dir, digest+".apk")
	now := time.Now()
	if _, err := os.Stat(final); err == nil {
		_ = os.Chtimes(final, now, now) // a reused upload lives another TTL
		return "upload:" + digest, nil
	}
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	tmp := final + ".tmp-" + hex.EncodeToString(nonce[:])
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return "", newADBError("adb_local_io", "アップロードを保存できません: %v", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", newADBError("adb_local_io", "アップロードを保存できません: %v", err)
	}
	return "upload:" + digest, nil
}

// sweepOld removes entries of dir last modified before ttl ago.
func sweepOld(dir string, ttl time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-ttl)
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// ---- GUI: connection test and device detection -----------------------------

// testADBConnection is TestConnection for adb: find adb and the device.
func (a *App) testADBConnection(conn Connection) ActionResult {
	if err := validateADBConnection(conn); err != nil {
		return ActionResult{OK: false, Code: err.code, Field: err.field, Message: err.message, ID: conn.ID}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeoutSeconds(conn.ConnectTimeout, 10)+adbProbeTimeout)
	defer cancel()
	target, err := resolveADBTarget(ctx, conn)
	name := conn.Name
	if strings.TrimSpace(name) == "" {
		name = "adb"
	}
	if err != nil {
		message := fmt.Sprintf("%s: %v", name, err)
		if errors.Is(err, context.DeadlineExceeded) {
			message = fmt.Sprintf("%s: adb の応答がありません（タイムアウト）", name)
		}
		a.recordConnectionTest(conn, "failed", message)
		code := adbErrorKind(err)
		if code == "" {
			code = "connect_failed"
		}
		return ActionResult{OK: false, Code: code, Message: message, ID: conn.ID}
	}
	message := fmt.Sprintf("%s: adb（%s、%s）で端末 %s を確認しました", name, target.bin.Path, target.bin.Source, adbDeviceName(target.device))
	a.recordConnectionTest(conn, "ok", message)
	return ActionResult{OK: true, Message: message, ID: conn.ID}
}

// ADBDeviceList is ListADBDevices' answer (the editor's 検出 button).
type ADBDeviceList struct {
	OK      bool        `json:"ok"`
	Message string      `json:"message"`
	ADB     adbBinary   `json:"adb"`
	Devices []adbDevice `json:"devices"`
}

// ListADBDevices runs `adb devices -l` with adbPath ("" = auto-detect), so
// the editor can bind a connection to one of several attached devices.
//
// The path comes from the editor form, also over the Web admin, so not any
// program may be started with it: only "" (auto-detect), the adbPath of a
// saved connection, or a file named adb / adb.exe (a typical platform-tools
// location). The Web call is recorded in admin_audit (webapi.go).
func (a *App) ListADBDevices(adbPath string) ADBDeviceList {
	if !a.adbProbePathAllowed(adbPath) {
		return ADBDeviceList{Devices: []adbDevice{}, Message: "adb のパスは、ファイル名が adb（Windows は adb.exe）のものか、保存済みの接続先の adbPath だけを指定できます"}
	}
	bin := resolveADBBinary(adbPath)
	out := ADBDeviceList{ADB: bin, Devices: []adbDevice{}}
	if !bin.Found {
		out.Message = bin.notFound().Error()
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), adbProbeTimeout)
	defer cancel()
	devices, err := listADBDevices(ctx, bin.Path)
	if err != nil {
		out.Message = err.Error()
		return out
	}
	out.OK = true
	out.Devices = append(out.Devices, devices...)
	out.Message = fmt.Sprintf("%d 台の端末が見つかりました（adb: %s）", len(devices), bin.Path)
	return out
}

// adbProbePathAllowed reports whether ListADBDevices may run adbPath.
func (a *App) adbProbePathAllowed(adbPath string) bool {
	p := strings.TrimSpace(adbPath)
	if p == "" || adbProgramName(p) {
		return true
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, conn := range a.conns {
		if conn.isADB() && strings.TrimSpace(conn.AdbPath) == p {
			return true
		}
	}
	return false
}

// adbProgramName reports a path whose file name is adb (adb.exe on Windows).
func adbProgramName(p string) bool {
	base := p
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(base, "adb.exe") || strings.EqualFold(base, "adb")
	}
	return base == "adb"
}

// adbHostEntry is a list_hosts row of an adb connection.
func adbHostEntry(conn Connection, inflight int, pending int) map[string]any {
	tags := conn.Tags
	if tags == nil {
		tags = []string{}
	}
	transport := "usb"
	if conn.AdbTransport != "" {
		transport = "tcp"
	}
	bin := resolveADBBinary(conn.AdbPath)
	adbInfo := map[string]any{"found": bin.Found, "source": bin.Source}
	if bin.Found {
		adbInfo["path"] = bin.Path
	}
	return map[string]any{
		"name":              conn.Name,
		"type":              "adb",
		"executable":        true,
		"tags":              tags,
		"description":       conn.Description,
		"connected":         inflight > 0,
		"inflight":          inflight,
		"pending_approvals": pending,
		"device_serial":     adbBoundSerial(conn),
		"transport":         transport,
		"adb":               adbInfo,
		// u10 and AI sessions are SSH only: say so instead of leaving the
		// agent to guess from missing fields.
		"ai_session_available": false,
	}
}
