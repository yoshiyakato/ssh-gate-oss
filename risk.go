package main

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
)

// Risk classification is allow-list based: a command is Low only when every
// part of it is a known read-only command called with plain arguments.
// Anything the classifier cannot read with certainty (quoting, escapes,
// expansions, redirections, control or invisible characters, code handed to
// an interpreter) is High, so new shell tricks fail closed instead of
// slipping through as Low. Commands that are neither allow-listed nor
// recognized as destructive are Medium.

// harmlessRedirects are the only redirections accepted; they discard output
// or merge stderr and cannot write anywhere else.
var harmlessRedirects = map[string]bool{
	"2>/dev/null": true, ">/dev/null": true, "1>/dev/null": true, "2>&1": true,
}

// commandAnalysis is the parsed view of a command line. reasons says, in
// Japanese for the approval screen and the agent (risk_reasons), why the line
// got its risk.
type commandAnalysis struct {
	risk     string
	usesSudo bool
	reasons  []string
}

// note records a reason once.
func (c *commandAnalysis) note(reason string) {
	if reason != "" && !slices.Contains(c.reasons, reason) {
		c.reasons = append(c.reasons, reason)
	}
}

// merge raises c to seg's risk and takes its reasons.
func (c *commandAnalysis) merge(seg commandAnalysis) {
	if seg.usesSudo {
		c.usesSudo = true
	}
	if riskRank[seg.risk] > riskRank[c.risk] {
		c.risk = seg.risk
	}
	for _, r := range seg.reasons {
		c.note(r)
	}
}

func highAnalysis(reason string) commandAnalysis {
	return commandAnalysis{risk: "High", usesSudo: true, reasons: []string{reason}}
}

func classifyRisk(command string) string {
	return analyzeCommand(command).risk
}

// riskReasons explains classifyRisk(command) (u03): the execute_command
// answer, get_request_status and the approval screen show it.
func riskReasons(command string) []string {
	return analyzeCommand(command).reasons
}

// commandUsesSudo reports whether the command elevates privileges. A command
// the classifier cannot read is assumed to.
func commandUsesSudo(command string) bool {
	a := analyzeCommand(command)
	return a.usesSudo || a.risk == "High"
}

// analyzeCommand classifies a command line sent with execute_command. Simple
// single-quoted arguments are read as their literal value (u03).
func analyzeCommand(command string) commandAnalysis {
	return analyzeCommandWith(command, true)
}

// analyzeCommandWith is analyzeCommand; with allowQuotes=false any quote is
// High as before u03 (AI session lines keep that rule, phase7 §3.2).
func analyzeCommandWith(command string, allowQuotes bool) commandAnalysis {
	command = strings.TrimSpace(command)
	if command == "" {
		return highAnalysis("空のコマンド")
	}
	masked, quoted := command, []string(nil)
	if allowQuotes && strings.ContainsRune(command, '\'') {
		var why string
		masked, quoted, why = maskSingleQuotes(command)
		if why != "" {
			return highAnalysis(why)
		}
	}
	if why := opaqueReason(masked); why != "" {
		return highAnalysis(why)
	}
	result := commandAnalysis{risk: "Low"}
	for _, segment := range splitSegments(masked) {
		if len(quoted) > 0 && len(segment) > 0 && strings.Contains(segment[0], quoteMarkerPrefix) {
			// 'rm' or FOO='x' in command position: the classifier does not
			// guess what a quoted command name or assignment does.
			return highAnalysis("命令名・代入が引用符で囲まれている")
		}
		result.merge(analyzeSegment(unmaskWords(segment, quoted)))
	}
	if len(quoted) > 0 {
		result.note("単一引用符の引数は中身を文字どおりの値として判定")
	}
	return result
}

// quoteMarkerPrefix starts the placeholder that stands in for a quoted span
// while the line is checked and split; a line that already contains it is
// High, so a placeholder can never come from the agent.
const quoteMarkerPrefix = "__sshgateq"

func quoteMarker(i int) string {
	return fmt.Sprintf("%s%d__", quoteMarkerPrefix, i)
}

// maskSingleQuotes replaces each '...' span with a placeholder and returns
// the spans' contents. A span is accepted only when it means the same in
// every common shell (sh, bash, zsh, fish, csh): no backslash (fish unescapes
// it inside single quotes), no ! (csh history), no control or invisible
// character and not empty. why is the reason a line is refused (High).
func maskSingleQuotes(command string) (masked string, quoted []string, why string) {
	if strings.Contains(command, quoteMarkerPrefix) {
		return "", nil, "予約された文字列 " + quoteMarkerPrefix + " を含む"
	}
	var b strings.Builder
	rest := command
	for {
		open := strings.IndexByte(rest, '\'')
		if open < 0 {
			b.WriteString(rest)
			break
		}
		closing := strings.IndexByte(rest[open+1:], '\'')
		if closing < 0 {
			return "", nil, "閉じていない単一引用符"
		}
		content := rest[open+1 : open+1+closing]
		if content == "" {
			return "", nil, "空の単一引用符"
		}
		for _, r := range content {
			if !quotedRuneOK(r) {
				return "", nil, fmt.Sprintf("単一引用符の中に使えない文字（%U）", r)
			}
		}
		b.WriteString(rest[:open])
		b.WriteString(quoteMarker(len(quoted)))
		quoted = append(quoted, content)
		rest = rest[open+1+closing+1:]
	}
	return b.String(), quoted, ""
}

// quotedRuneOK is what may appear inside an accepted single-quoted span:
// printable ASCII (space included) except \ and !, and the non-ASCII
// characters opaqueReason accepts outside quotes.
func quotedRuneOK(r rune) bool {
	if r <= unicode.MaxASCII {
		return r >= 0x20 && r < 0x7f && r != '\\' && r != '!'
	}
	return unicode.IsPrint(r) && !unicode.Is(unicode.Cf, r) && !unicode.IsSpace(r) && !invisibleRune(r)
}

// unmaskWords puts the quoted contents back into the words of a segment.
func unmaskWords(words []string, quoted []string) []string {
	if len(quoted) == 0 {
		return words
	}
	out := make([]string, len(words))
	for i, w := range words {
		for j := len(quoted) - 1; j >= 0; j-- {
			// Highest index first: __sshgateq1__ is not a prefix of
			// __sshgateq10__ (the trailing __ ends each marker), but this
			// keeps the replacement order obvious.
			w = strings.ReplaceAll(w, quoteMarker(j), quoted[j])
		}
		out[i] = w
	}
	return out
}

// opaqueCommand reports characters whose meaning depends on shell parsing the
// classifier does not do. Plain arguments in other scripts (for example a
// Japanese search word) are fine; control, format and non-space whitespace
// characters are not.
func opaqueCommand(command string) bool {
	return opaqueReason(command) != ""
}

// opaqueReason is opaqueCommand with the reason (empty when the line can be
// read).
func opaqueReason(command string) string {
	for _, field := range strings.Fields(command) {
		if harmlessRedirects[field] {
			continue
		}
		for _, r := range field {
			if r > unicode.MaxASCII {
				if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) || invisibleRune(r) {
					return fmt.Sprintf("見えない文字・制御文字（%U）を含む", r)
				}
				continue
			}
			if r < 0x20 || r == 0x7f {
				return fmt.Sprintf("制御文字（%U）を含む", r)
			}
			switch r {
			case '\'', '"', '\\', '$', '`', '(', ')', '{', '}', '<', '>', '!', '#':
				return fmt.Sprintf("シェルが解釈する記号 %c を含む（引用符・変数展開・リダイレクト等は読み取れない）", r)
			}
		}
	}
	// Only spaces and tabs may separate words; newlines, CR and the like
	// would start new commands the splitter does not see.
	for _, r := range command {
		if unicode.IsSpace(r) && r != ' ' && r != '\t' {
			return fmt.Sprintf("改行など空白以外の区切り（%U）を含む", r)
		}
	}
	// A lone & runs a command in the background, which also separates
	// commands; && is handled by splitSegments.
	stripped := strings.ReplaceAll(strings.ReplaceAll(command, "&&", ""), "2>&1", "")
	if strings.Contains(stripped, "&") {
		return "& によるバックグラウンド実行を含む"
	}
	return ""
}

// invisibleRune reports characters that unicode.IsPrint accepts but that draw
// as nothing or as a blank: combining and enclosing marks (variation
// selectors, U+034F, U+17B4/5 are Mn), Hangul fillers (Lo) and the braille
// blank (So). The approval screen marks the same set (approvals.js).
func invisibleRune(r rune) bool {
	if unicode.In(r, unicode.Mn, unicode.Me) {
		return true
	}
	switch r {
	case 0x115F, 0x1160, 0x3164, 0xFFA0, 0x2800, 0x034F, 0x17B4, 0x17B5:
		return true
	}
	return (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF)
}

// splitSegments splits on ; | && ||. Each segment is one simple command.
func splitSegments(command string) [][]string {
	var segments [][]string
	var current []string
	for _, field := range strings.Fields(strings.NewReplacer(
		"&&", " ; ", "||", " ; ", "|", " ; ", ";", " ; ",
	).Replace(command)) {
		if field == ";" {
			segments = append(segments, current)
			current = nil
			continue
		}
		if harmlessRedirects[field] {
			continue
		}
		current = append(current, field)
	}
	return append(segments, current)
}

// wrapperSpec lists every option a wrapper is known to accept. args take a
// value (as the next word, after '=' for long options, or attached to a short
// option); flags do not; shell options make the wrapper run a shell or edit
// files, so the line is High. Any option not listed is High: the classifier
// cannot tell which word is the command that runs (fail closed).
//
// optional options take a value only when it is attached (-n1024,
// --nofile=1024), never as the next word. needs lists options of which one
// must be given (runuser runs a shell without -u). operands is how many
// words the wrapper reads before the command (taskset's mask, chroot's new
// root). cmdRequired wrappers start a shell when no command follows, so a
// bare one is High. privileged wrappers change the user or the namespaces
// (counted like sudo for RequireApprovalSudo).
type wrapperSpec struct {
	args, flags, shell []string
	optional, needs    []string
	operands           int
	// shellJoin wrappers run the rest of the line through sh -c (watch
	// without -x, sg): it is classified as a shell line.
	shellJoin   bool
	cmdRequired bool
	privileged  bool
}

var wrappers = map[string]wrapperSpec{
	"sudo": {
		args: []string{"-u", "--user", "-g", "--group", "-h", "--host", "-p", "--prompt", "-C", "--close-from",
			"-D", "--chdir", "-R", "--chroot", "-r", "--role", "-t", "--type", "-U", "--other-user", "-T", "--command-timeout"},
		flags: []string{"-A", "--askpass", "-b", "--background", "-B", "--bell", "-E", "--preserve-env", "-H", "--set-home",
			"-k", "--reset-timestamp", "-K", "--remove-timestamp", "-l", "--list", "-n", "--non-interactive",
			"-N", "--no-update", "-P", "--preserve-groups", "-S", "--stdin", "-v", "--validate", "-V", "--version"},
		shell: []string{"-s", "--shell", "-i", "--login", "-e", "--edit"},
	},
	"doas": {args: []string{"-u", "-C"}, flags: []string{"-n", "-L"}, shell: []string{"-s"}},
	"env": {
		args: []string{"-u", "--unset", "-C", "--chdir"},
		flags: []string{"-", "-i", "--ignore-environment", "-0", "--null", "-v", "--debug",
			"--default-signal", "--ignore-signal", "--block-signal", "--list-signal-handling"},
		shell: []string{"-S", "--split-string"},
	},
	"nice":    {args: []string{"-n", "--adjustment"}},
	"ionice":  {args: []string{"-c", "--class", "-n", "--classdata", "-p", "--pid", "-P", "--pgid", "-u", "--uid"}, flags: []string{"-t", "--ignore"}},
	"nohup":   {},
	"timeout": {args: []string{"-s", "--signal", "-k", "--kill-after"}, flags: []string{"--preserve-status", "--foreground", "-v", "--verbose"}},
	// time -o/--output writes a file, so only -p is accepted.
	"time":    {flags: []string{"-p"}},
	"command": {flags: []string{"-p"}},
	"stdbuf":  {args: []string{"-i", "--input", "-o", "--output", "-e", "--error"}},
	"xargs": {
		args: []string{"-I", "--replace", "-n", "--max-args", "-P", "--max-procs", "-L", "--max-lines", "-d", "--delimiter",
			"-E", "-s", "--max-chars", "-a", "--arg-file", "--process-slot-var"},
		flags: []string{"-0", "--null", "-r", "--no-run-if-empty", "-t", "--verbose", "-p", "--interactive",
			"-x", "--exit", "-o", "--open-tty", "--show-limits"},
	},
	// Final audit (recheck): more programs that run the next words as a
	// command. Without them `setsid rm -rf /` was Medium.
	"setsid":  {flags: []string{"-c", "--ctty", "-f", "--fork", "-w", "--wait"}},
	"taskset": {flags: []string{"-a", "--all-tasks", "-c", "--cpu-list"}, shell: []string{"-p", "--pid"}, operands: 1},
	"chrt": {
		args:     []string{"-T", "--sched-runtime", "-P", "--sched-period", "-D", "--sched-deadline"},
		flags:    []string{"-a", "--all-tasks", "-b", "--batch", "-d", "--deadline", "-f", "--fifo", "-i", "--idle", "-o", "--other", "-r", "--rr", "-R", "--reset-on-fork", "-v", "--verbose"},
		shell:    []string{"-p", "--pid", "-m", "--max"},
		operands: 1,
	},
	"chroot": {args: []string{"--userspec", "--groups"}, flags: []string{"--skip-chdir"}, operands: 1, cmdRequired: true, privileged: true},
	"nsenter": {
		args: []string{"-t", "--target", "-S", "--setuid", "-G", "--setgid"},
		flags: []string{"-a", "--all", "-m", "--mount", "-u", "--uts", "-i", "--ipc", "-n", "--net", "-p", "--pid", "-U", "--user",
			"-C", "--cgroup", "-T", "--time", "--preserve-credentials", "-F", "--no-fork", "-Z", "--follow-context"},
		optional:    []string{"-r", "--root", "-w", "--wd"},
		cmdRequired: true, privileged: true,
	},
	"unshare": {
		args: []string{"--propagation", "--setgroups", "-S", "--setuid", "-G", "--setgid", "-R", "--root", "-w", "--wd", "-l", "--load-interp"},
		flags: []string{"-m", "--mount", "-u", "--uts", "-i", "--ipc", "-n", "--net", "-p", "--pid", "-U", "--user", "-C", "--cgroup",
			"-T", "--time", "-f", "--fork", "-r", "--map-root-user", "-c", "--map-current-user", "--mount-proc", "--kill-child",
			"--keep-caps", "--map-auto", "--map-user", "--map-group", "--map-users", "--map-groups", "--monotonic", "--boottime"},
		cmdRequired: true, privileged: true,
	},
	"flock": {
		args:     []string{"-w", "--wait", "--timeout", "-E", "--conflict-exit-code"},
		flags:    []string{"-s", "--shared", "-x", "-e", "--exclusive", "-n", "--nb", "--nonblock", "-u", "--unlock", "-o", "--close", "-F", "--no-fork", "--verbose"},
		shell:    []string{"-c", "--command"},
		operands: 1,
	},
	"logwrapper": {flags: []string{"-a", "-d", "-k", "-x"}},
	"watch": {
		shellJoin: true,
		args:      []string{"-n", "--interval", "-q", "--equexit"},
		flags:     []string{"-b", "--beep", "-e", "--errexit", "-g", "--chgexit", "-t", "--no-title", "-w", "--no-wrap", "-x", "--exec", "-c", "--color", "-C", "--no-color", "-p", "--precise", "-r", "--no-rerun"},
		optional:  []string{"-d", "--differences"},
	},
	"strace": {
		args: []string{"-o", "--output", "-e", "-p", "--attach", "-s", "--string-limit", "-u", "--user", "-E", "--env", "-a", "--columns",
			"-P", "--trace-path", "-I", "--interruptible", "-b", "--detach-on", "-X", "--const-print-style", "-O", "--summary-wide", "-S", "--summary-sort-by", "-U", "--summary-columns"},
		flags: []string{"-f", "--follow-forks", "-ff", "-c", "--summary-only", "-C", "--summary", "-d", "--debug", "-D", "--daemonize", "-i", "--instruction-pointer",
			"-k", "--stack-trace", "-q", "--quiet", "-qq", "-r", "--relative-timestamps", "-t", "--absolute-timestamps", "-tt", "-ttt", "-T", "--syscall-times",
			"-v", "--no-abbrev", "-x", "-xx", "-y", "--decode-fds", "-yy", "-w", "--summary-wall-clock", "-z", "--successful-only", "-Z", "--failed-only", "-n", "--syscall-number"},
	},
	"ltrace": {
		args:  []string{"-o", "--output", "-e", "-p", "-s", "-u", "-a", "--align", "-A", "-D", "--debug", "-l", "--library", "-L", "-n", "--indent", "-x", "-F", "--config", "-w", "--where"},
		flags: []string{"-b", "--no-signals", "-c", "-C", "--demangle", "-f", "-h", "--help", "-i", "-r", "-S", "-t", "-tt", "-ttt", "-T", "-V", "--version"},
	},
	"sg":      {shell: []string{"-c"}, operands: 1, cmdRequired: true, privileged: true, shellJoin: true},
	"runuser": {args: []string{"-u", "--user", "-g", "--group", "-G", "--supp-group", "-w", "--whitelist-environment"}, flags: []string{"-m", "-p", "--preserve-environment"}, shell: []string{"-c", "--command", "-s", "--shell", "-l", "--login", "-", "--session-command", "-P", "--pty"}, needs: []string{"-u", "--user"}, cmdRequired: true, privileged: true},
	"setpriv": {
		args: []string{"--reuid", "--regid", "--ruid", "--rgid", "--euid", "--egid", "--groups", "--securebits", "--pdeathsig", "--inh-caps", "--ambient-caps",
			"--bounding-set", "--selinux-label", "--apparmor-profile", "--landlock-access", "--landlock-rule", "--seccomp-filter"},
		flags:       []string{"--nnp", "--no-new-privs", "--clear-groups", "--keep-groups", "--init-groups", "--reset-env"},
		shell:       []string{"-d", "--dump"},
		cmdRequired: true, privileged: true,
	},
	"prlimit": {
		args:  []string{"-o", "--output"},
		flags: []string{"--noheadings", "--raw", "--verbose"},
		shell: []string{"-p", "--pid"},
		optional: []string{"-c", "--core", "-d", "--data", "-e", "--nice", "-f", "--fsize", "-i", "--sigpending", "-l", "--memlock", "-m", "--rss",
			"-n", "--nofile", "-q", "--msgqueue", "-r", "--rtprio", "-s", "--stack", "-t", "--cpu", "-u", "--nproc", "-v", "--as", "-x", "--locks", "-y", "--rttime"},
		cmdRequired: true,
	},
	"systemd-run": {
		args: []string{"-u", "--unit", "-p", "--property", "--description", "--slice", "-E", "--setenv", "--working-directory", "-H", "--host", "-M", "--machine",
			"--on-active", "--on-boot", "--on-startup", "--on-unit-active", "--on-unit-inactive", "--on-calendar", "--on-clock-change", "--on-timezone-change",
			"--uid", "--gid", "--nice", "--path-property", "--socket-property", "--timer-property", "--service-type", "--expand-environment"},
		flags: []string{"--user", "--system", "--scope", "-r", "--remain-after-exit", "-t", "--pty", "-P", "--pipe", "-q", "--quiet", "-G", "--collect",
			"--wait", "--no-block", "--no-ask-password", "--same-dir", "-d", "--slice-inherit", "-v", "--verbose"},
		shell:       []string{"-S", "--shell"},
		cmdRequired: true, privileged: true,
	},
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// peelWrapperOptions consumes the wrapper's own options and returns the words
// that form the command it runs. ok is false when an option is unknown or
// runs a shell.
func peelWrapperOptions(name string, spec wrapperSpec, words []string) (rest []string, ok bool) {
	needed := len(spec.needs) == 0
	finish := func(words []string) ([]string, bool) {
		if !needed {
			return nil, false
		}
		return finishWrapper(name, spec, words)
	}
	for len(words) > 0 {
		w := words[0]
		switch {
		case w == "--":
			words = words[1:]
			return finish(words)
		case name == "env" && isAssignment(w):
			words = words[1:]
			continue
		case name == "nice" && len(w) > 1 && w[0] == '-' && isNumber(w):
			words = words[1:]
			continue
		case name == "command" && (w == "-v" || w == "-V"):
			// command -v only looks the name up; nothing runs.
			return nil, true
		case !strings.HasPrefix(w, "-") || (w == "-" && name != "env" && !contains(spec.shell, "-")):
			return finish(words)
		}
		words = words[1:]
		if strings.HasPrefix(w, "--") || w == "-" {
			key, _, hasValue := strings.Cut(w, "=")
			if contains(spec.needs, key) {
				needed = true
			}
			switch {
			case contains(spec.shell, key):
				return nil, false
			case contains(spec.optional, key):
			case contains(spec.args, key):
				if !hasValue {
					if len(words) == 0 {
						return nil, false
					}
					words = words[1:]
				}
			case contains(spec.flags, key):
			default:
				return nil, false
			}
			continue
		}
		// A short option cluster such as -nu root or -n1.
		for i := 1; i < len(w); i++ {
			o := "-" + w[i:i+1]
			if contains(spec.needs, o) {
				needed = true
			}
			if contains(spec.shell, o) {
				return nil, false
			}
			if contains(spec.optional, o) {
				break // the rest of the cluster is its value
			}
			if contains(spec.args, o) {
				if i == len(w)-1 {
					if len(words) == 0 {
						return nil, false
					}
					words = words[1:]
				}
				break
			}
			if !contains(spec.flags, o) {
				return nil, false
			}
		}
	}
	return finish(words)
}

// finishWrapper takes the operands a wrapper reads before the command.
func finishWrapper(name string, spec wrapperSpec, words []string) ([]string, bool) {
	if name == "timeout" {
		if len(words) == 0 || !isDuration(words[0]) {
			return nil, false
		}
		words = words[1:]
	}
	if len(words) < spec.operands {
		return nil, false
	}
	words = words[spec.operands:]
	if spec.operands > 0 && len(words) > 0 && strings.HasPrefix(words[0], "-") {
		// sg group -c cmd, flock file -c cmd: options after the operand
		// (a shell, or not read) are High.
		return nil, false
	}
	if spec.cmdRequired && len(words) == 0 {
		return nil, false // starts a shell
	}
	return words, true
}

// interpreters run code given as an argument, a file or stdin.
var interpreters = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "csh": true, "tcsh": true, "fish": true,
	"mksh": true, "ash": true, "hush": true, "toysh": true,
	"python": true, "python2": true, "python3": true, "perl": true, "ruby": true, "node": true, "php": true,
	"lua": true, "awk": true, "gawk": true, "mawk": true, "nawk": true, "tclsh": true, "expect": true,
	"eval": true, "exec": true, "source": true, ".": true, "busybox": true, "su": true, "script": true,
	"newgrp": true,
}

func analyzeSegment(words []string) commandAnalysis {
	return analyzeSegmentWith(words, nil, nil, nil)
}

// segmentRule classifies the command a segment runs once leading
// assignments and wrappers are peeled (base is path.Base of the command
// name). ok=false leaves the command to the generic rules. type=adb uses it
// for the Android rules (phase8-adb.md §6.2), so a wrapper cannot hide them.
type segmentRule func(base string, args []string) (commandAnalysis, bool)

// laterHighRule reports whether a word (base, with the words after it) is a
// command name the rule knows (known) and whether it is High on its own;
// used by the later-word fallback (laterHighCommand). It must not recurse
// into analyzeSegmentWith.
type laterHighRule func(base string, args []string) (high bool, known bool)

// lineRule classifies a whole command line found inside a word (a quoted
// argument that a wrapper or an unknown program may hand to sh -c). nil is
// analyzeCommandWith(line, false): no quotes inside.
type lineRule func(line string) commandAnalysis

func analyzeSegmentWith(words []string, rule segmentRule, later laterHighRule, line lineRule) commandAnalysis {
	if line == nil {
		line = func(l string) commandAnalysis { return analyzeCommandWith(l, false) }
	}
	result := commandAnalysis{risk: "Low"}
	raise := func(risk string, reason string) {
		if riskRank[risk] > riskRank[result.risk] {
			result.risk = risk
		}
		result.note(reason)
	}
	if len(words) == 0 {
		return result
	}
	// Leading VAR=value assignments change the command's environment.
	for len(words) > 0 && isAssignment(words[0]) {
		raise("Medium", "環境変数を設定して実行（VAR=…）")
		words = words[1:]
	}
	// Peel wrappers: sudo, env, xargs and the like run the next command.
	for len(words) > 0 {
		name := path.Base(words[0])
		opts, ok := wrappers[name]
		if !ok {
			break
		}
		// Running something through a wrapper is never Low on its own.
		if name == "sudo" || name == "doas" {
			result.usesSudo = true
			raise("Medium", name+" で権限を上げて実行")
		} else if opts.privileged {
			result.usesSudo = true
			raise("Medium", name+" で権限・名前空間を変えて実行")
		} else {
			raise("Medium", name+" 経由で実行")
		}
		rest, ok := peelWrapperOptions(name, opts, words[1:])
		if !ok {
			return highAnalysis(name + " のオプションを読み取れない（シェル起動・ファイル編集・未知のオプション）")
		}
		if opts.shellJoin && !(name == "watch" && watchExecMode(words[1:len(words)-len(rest)])) {
			// watch (without -x) and sg hand the rest to sh -c: read it as
			// a shell line, so watch 'rm -rf /x' is rm (second recheck).
			if len(rest) > 0 {
				result.note(name + " は後ろを sh -c で実行する（中のコマンドで判定）")
				result.merge(line(strings.Join(rest, " ")))
			}
			return result
		}
		words = rest
	}
	if len(words) == 0 {
		return result
	}
	if strings.ContainsAny(words[0], " \t") {
		// A quoted command name after a wrapper ('rm -rf /x'): read the
		// words as the shell line they look like (fail closed).
		result.merge(line(strings.Join(words, " ")))
		return result
	}
	name := words[0]
	if strings.ContainsAny(name, "*?[]") {
		// A glob in command position lets the shell pick the program.
		return highAnalysis("命令名にワイルドカードを含む")
	}
	base := path.Base(name)
	args := words[1:]
	if rule != nil {
		if inner, ok := rule(base, args); ok {
			result.merge(inner)
			if result.risk == "Medium" {
				if why := laterHighCommand(base, args, later, line); why != "" {
					raise("High", why)
				}
			}
			return result
		}
	}
	shown := reasonName(base)
	switch {
	case interpreters[base]:
		raise("High", shown+" は任意のコードを実行できる")
	case destructiveCommand(base, args):
		raise("High", shown+" は削除・停止など元に戻せない変更を伴う")
	case readOnlyCommand(base, args):
		// stays at the level the wrappers set
		result.note(shown + " は読み取り専用（許可一覧）")
	default:
		raise("Medium", shown+" は読み取り専用の許可一覧にない（またはこの使い方は書き込みを伴う）")
		if why := laterHighCommand(base, args, later, line); why != "" {
			raise("High", why)
		}
	}
	return result
}

// laterHighNames are the command names the later-word fallback checks
// (destructiveCommand's names; interpreters are checked as well).
var laterHighNames = map[string]bool{
	"rm": true, "rmdir": true, "shred": true, "unlink": true, "shutdown": true, "reboot": true, "halt": true, "poweroff": true,
	"init": true, "telinit": true, "iptables": true, "ip6tables": true, "nft": true, "ufw": true, "firewall-cmd": true,
	"userdel": true, "usermod": true, "groupdel": true, "passwd": true, "chpasswd": true, "dd": true, "fdisk": true,
	"sfdisk": true, "parted": true, "wipefs": true, "mkswap": true, "swapoff": true, "kill": true, "killall": true,
	"pkill": true, "zfs": true, "zpool": true, "lvremove": true, "vgremove": true, "pvremove": true, "umount": true,
	"chmod": true, "chown": true, "chgrp": true, "setfacl": true, "crontab": true, "find": true, "systemctl": true, "service": true,
}

// namesOnlyCommand reports a command whose arguments are names or search
// patterns that it looks up, never runs: man rm, type rm, git grep reboot.
// Options that start a program (man -P / -H, git grep -O) do not count.
func namesOnlyCommand(name string, args []string) bool {
	switch name {
	case "man":
		return !hasShortFlag(args, 'P') && !hasShortFlag(args, 'H') && !hasArg(args, "--pager", "--html", "--browser") && !hasArgPrefix(args, "--pager=", "--html=")
	case "type", "whatis", "apropos", "locate", "mlocate", "plocate", "whereis":
		return true
	case "git":
		return len(args) > 0 && args[0] == "grep" && !hasArgPrefix(args, "-O", "--open-files-in-pager")
	case "dpkg", "dpkg-query":
		return len(args) > 0 && (args[0] == "-l" || args[0] == "--list" || args[0] == "-s" || args[0] == "--status" || args[0] == "-L" || args[0] == "--listfiles" || args[0] == "-S" || args[0] == "--search")
	case "apt", "apt-cache":
		return len(args) > 0 && (args[0] == "show" || args[0] == "search" || args[0] == "policy" || args[0] == "list" || args[0] == "showpkg" || args[0] == "depends" || args[0] == "rdepends")
	case "rpm":
		return len(args) > 0 && (args[0] == "-q" || strings.HasPrefix(args[0], "-q"))
	}
	return false
}

// watchExecMode reports watch -x / --exec among watch's options: then the
// command runs without sh -c.
func watchExecMode(opts []string) bool {
	for _, o := range opts {
		if o == "--exec" {
			return true
		}
		if strings.HasPrefix(o, "-") && !strings.HasPrefix(o, "--") {
			// -x alone or in a cluster before an option that takes a value
			// (-xn1).
			for _, c := range o[1:] {
				if c == 'x' {
					return true
				}
				if c == 'n' || c == 'q' || c == 'd' {
					break
				}
			}
		}
	}
	return false
}

// laterHighChecks bounds how many named words one segment checks; a segment
// with more is High (fail closed).
const laterHighChecks = 64

// laterHighCommand is the fallback for a command the classifier does not
// know (Medium): an unknown program may run its arguments as a command
// (setsid, taskset, chrt, ... before they were listed), so when any later
// word is itself a High command (rm, dd, reboot, an interpreter, and for
// type=adb pm uninstall, svc power reboot, ...), the segment is High. This
// prefers false alarms (git rm -r is High) to letting a new wrapper lower
// High to Medium (final audit). It returns the reason, or "".
//
// A later word with a space (a quoted argument: ssh host 'rm -rf /',
// tmux new '…', foo -c '…') is read as a shell line too, and High inside is
// High (second recheck). Commands whose arguments are names or patterns and
// never run (man, type, whatis, apropos, locate, git grep, dpkg -l,
// apt show) are left as they are (namesOnlyCommand).
func laterHighCommand(name string, args []string, later laterHighRule, line lineRule) string {
	if why := launchOptionHigh(name, args); why != "" {
		return why
	}
	if namesOnlyCommand(name, args) {
		return ""
	}
	skip := messageWords(name, args)
	checks := 0
	for i, w := range args {
		if skip[i] {
			continue
		}
		// Third recheck: the whole word, its value after '=' and the value
		// attached to a short option (-e'…') may be run by sh -c (ssh host
		// 'id;reboot', foo --cmd='rm -rf /', ssh -oProxyCommand=…).
		for _, part := range wordValues(w) {
			if strings.ContainsAny(part, shellMetaChars) {
				return "引数（" + reasonName(part) + "）にシェルの記号（; & | $ ` ( ) { } < >）があり sh -c などで実行されうる"
			}
			if strings.ContainsAny(part, " \t") {
				if checks++; checks > laterHighChecks {
					return "命令名のような語が多すぎて判定できない"
				}
				if line != nil && line(part).risk == "High" {
					return "引用符の中の命令（" + reasonName(part) + "）が High（sh -c などで実行されうる）"
				}
			}
		}
		if strings.ContainsAny(w, " \t") || strings.HasPrefix(w, "-") {
			continue
		}
		base := path.Base(w)
		if interpreters[base] {
			return "後ろの語 " + reasonName(base) + " が任意のコードを実行する命令として実行されうる"
		}
		rest := args[i+1:]
		named := laterHighNames[base] || strings.HasPrefix(base, "mkfs")
		high := named && destructiveCommand(base, rest)
		if later != nil && !high {
			h, known := later(base, rest)
			high, named = h, named || known
		}
		if !named {
			continue
		}
		if checks++; checks > laterHighChecks {
			return "命令名のような語が多すぎて判定できない"
		}
		if high {
			return "後ろの語 " + reasonName(base) + " が削除・停止など元に戻せない命令として実行されうる"
		}
	}
	return ""
}

// shellMetaChars in an argument of a command the classifier does not know
// make the line High: the program may hand it to sh -c. (Unquoted they are
// already High in opaqueReason; these come from single-quoted words.)
const shellMetaChars = ";&|$`(){}<>\n"

// wordValues are the parts of an argument checked for a hidden command: the
// whole word, the part after the first '=', and for -x… the part after the
// option letter.
func wordValues(w string) []string {
	out := []string{w}
	if _, v, ok := strings.Cut(w, "="); ok && v != "" {
		out = append(out, v)
	}
	if len(w) > 2 && w[0] == '-' && w[1] != '-' && isASCIILetter(w[1]) {
		out = append(out, w[2:])
	}
	return out
}

func isASCIILetter(c byte) bool { return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') }

// messageWords marks the message of git commit / tag / merge -m (and
// --message): a message is stored, not run, so it is not scanned.
func messageWords(name string, args []string) map[int]bool {
	if name != "git" || len(args) == 0 {
		return nil
	}
	switch args[0] {
	case "commit", "tag", "merge":
	default:
		return nil
	}
	skip := map[int]bool{}
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--message" || a == "-m":
			skip[i+1] = true
			i++
		case strings.HasPrefix(a, "--message="):
			skip[i] = true
		case len(a) > 1 && a[0] == '-' && a[1] != '-':
			// A short cluster: -am msg, -mmsg, -am'msg'.
			if j := strings.IndexByte(a, 'm'); j > 0 {
				if j == len(a)-1 {
					skip[i+1] = true
					i++
				} else {
					skip[i] = true
				}
			}
		}
	}
	return skip
}

// gitLaunchKeys are git -c keys whose value git runs as a program.
var gitLaunchKeys = []string{
	"core.pager", "core.sshcommand", "core.editor", "core.fsmonitor", "core.hookspath", "core.askpass", "core.gitproxy",
	"diff.external", "sequence.editor", "credential.helper", "gpg.program", "gpg.ssh.program", "gpg.x509.program",
	"uploadpack.packobjectshook", "web.browser", "merge.tool", "diff.tool", "pager.", "alias.", "filter.", "difftool.",
	"mergetool.", "browser.", "man.", "remote.", "url.", "include.", "includeif.", "credential.", "ssh.", "protocol.",
}

// sshLaunchKeys are ssh -o options that run a local or remote command.
var sshLaunchKeys = []string{"proxycommand", "localcommand", "knownhostscommand", "permitlocalcommand", "remotecommand", "match", "include"}

// launchOptionHigh reports an option that makes the program start another
// program, whatever its value says: man -P / --pager / -H / --html (and
// abbreviations), git grep -O / --open-files-in-pager, git -c core.pager=…
// and similar keys, ssh / scp / sftp -o ProxyCommand=… and -F.
func launchOptionHigh(name string, args []string) string {
	switch name {
	case "man":
		if hasShortFlag(args, 'P') || hasShortFlag(args, 'H') || hasArgPrefix(args, "--pag", "--htm", "--browser") ||
			hasArg(args, "--pager", "--html") {
			return "man のページャ・ブラウザの指定は任意の命令を起動する"
		}
	case "git":
		for i, a := range args {
			var kv string
			switch {
			case a == "-c" && i+1 < len(args):
				kv = args[i+1]
			case strings.HasPrefix(a, "-c") && len(a) > 2:
				kv = a[2:]
			case strings.HasPrefix(a, "--config-env"):
				return "git --config-env は設定値で命令を起動できる"
			}
			if kv != "" {
				key, _, _ := strings.Cut(strings.ToLower(kv), "=")
				for _, k := range gitLaunchKeys {
					if key == k || (strings.HasSuffix(k, ".") && strings.HasPrefix(key, k)) {
						return "git -c " + reasonName(key) + " は命令を起動する設定"
					}
				}
			}
		}
		if len(args) > 0 && args[0] == "grep" && (hasShortFlag(args[1:], 'O') || hasArgPrefix(args[1:], "--open")) {
			return "git grep -O / --open-files-in-pager は任意の命令を起動する"
		}
	case "ssh", "scp", "sftp", "slogin", "autossh":
		for i, a := range args {
			var opt string
			switch {
			case a == "-F" || (strings.HasPrefix(a, "-F") && len(a) > 2):
				return name + " -F（設定ファイル）は ProxyCommand などで命令を起動できる"
			case a == "-o" && i+1 < len(args):
				opt = args[i+1]
			case strings.HasPrefix(a, "-o") && len(a) > 2:
				opt = a[2:]
			}
			if opt != "" {
				fields := strings.FieldsFunc(opt, func(r rune) bool { return r == '=' || r == ' ' || r == '\t' })
				if len(fields) == 0 {
					return name + " -o の値を読み取れない"
				}
				if key := strings.ToLower(fields[0]); contains(sshLaunchKeys, key) {
					return name + " -o " + reasonName(key) + " は命令を起動する"
				}
			}
		}
	}
	return ""
}

// reasonName bounds a command name quoted in a reason.
func reasonName(name string) string {
	const max = 40
	if r := []rune(name); len(r) > max {
		return string(r[:max]) + "…"
	}
	return name
}

// isAssignment reports a shell assignment prefix, NAME=value or NAME+=value
// (bash and zsh accept both before a command). Shells only accept ASCII
// names.
func isAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	name := strings.TrimSuffix(word[:eq], "+")
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func isNumber(word string) bool {
	word = strings.TrimPrefix(word, "-")
	return word != "" && strings.Trim(word, "0123456789") == ""
}

func isDuration(word string) bool {
	return word != "" && strings.Trim(strings.TrimRight(word, "smhd"), "0123456789.") == ""
}

// hasArg reports any of values among args. A long option also matches its
// "=value" form and the abbreviations getopt_long accepts (--out for
// --output), so a shortened spelling cannot slip past.
func hasArg(args []string, values ...string) bool {
	for _, a := range args {
		key, _, _ := strings.Cut(a, "=")
		for _, v := range values {
			if a == v {
				return true
			}
			if strings.HasPrefix(v, "--") && strings.HasPrefix(a, "--") && len(key) > 2 && strings.HasPrefix(v, key) {
				return true
			}
		}
	}
	return false
}

func hasArgPrefix(args []string, prefixes ...string) bool {
	for _, a := range args {
		for _, p := range prefixes {
			if strings.HasPrefix(a, p) {
				return true
			}
		}
	}
	return false
}

// hasShortFlag reports a single-dash option cluster containing flag, so
// "-Rf" contains R.
func hasShortFlag(args []string, flag byte) bool {
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' && a[1] != '-' && strings.IndexByte(a[1:], flag) >= 0 {
			return true
		}
	}
	return false
}

// firstOperand is the first argument that is not an option.
func firstOperand(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

func destructiveCommand(name string, args []string) bool {
	switch name {
	case "rm", "rmdir", "shred", "unlink", "shutdown", "reboot", "halt", "poweroff", "init", "telinit",
		"iptables", "ip6tables", "nft", "ufw", "firewall-cmd", "userdel", "usermod", "groupdel",
		"passwd", "chpasswd", "dd", "fdisk", "sfdisk", "parted", "wipefs", "mkswap", "swapoff",
		"kill", "killall", "pkill", "zfs", "zpool", "lvremove", "vgremove", "pvremove", "umount":
		return true
	case "chmod", "chown", "chgrp", "setfacl":
		return hasShortFlag(args, 'R') || hasArg(args, "--recursive")
	case "crontab":
		return hasShortFlag(args, 'r')
	case "find":
		return hasArg(args, "-delete", "-exec", "-execdir", "-ok", "-okdir")
	case "systemctl", "service":
		return !readOnlyCommand(name, args) && hasArg(args, "stop", "restart", "disable", "mask", "kill",
			"isolate", "poweroff", "reboot", "halt", "suspend", "hibernate", "rescue", "emergency", "daemon-reexec")
	}
	return strings.HasPrefix(name, "mkfs")
}

// readOnlyCommand is the allow list. Each entry rejects the options that
// write files, change state or run other programs.
func readOnlyCommand(name string, args []string) bool {
	switch name {
	case "ls", "cat", "head", "tail", "wc", "df", "du", "free", "uptime", "uname", "whoami", "id",
		"pwd", "stat", "which", "grep", "egrep", "fgrep", "uniq", "cut", "nl", "echo", "printf",
		"true", "false", "nproc", "arch", "lsblk", "lscpu", "lsof", "netstat", "printenv",
		"basename", "dirname", "realpath", "readlink", "md5sum", "sha1sum", "sha256sum", "sha512sum",
		"cksum", "tac", "rev", "column", "groups", "users", "who", "w", "last", "vmstat", "iostat",
		"mpstat", "sleep", "test", "tr", "diff", "cmp", "comm", "getent", "dig", "host", "nslookup",
		"ping", "tty", "locale", "sha256", "md5", "exit", "yes", "seq":
		// uniq writes its second operand.
		return !(name == "uniq" && len(nonOptions(args)) > 1)
	case "ss":
		// ss -K / --kill closes sockets and -D / --diag=FILE writes a file.
		return !hasShortFlag(args, 'K') && !hasShortFlag(args, 'D') && !hasArg(args, "--kill", "--diag")
	case "hostname":
		// -F/--file and -b/--boot set the name; -FX and --file=X carry the
		// value in the same word.
		return len(nonOptions(args)) == 0 && !hasShortFlag(args, 'F') && !hasShortFlag(args, 'b') &&
			!hasArg(args, "--file", "--boot")
	case "file":
		// file -C / --compile writes a .mgc file.
		return !hasShortFlag(args, 'C') && !hasArg(args, "--compile")
	case "date":
		return !hasArg(args, "--set") && !dateSetsClock(args)
	case "sort":
		return !hasShortFlag(args, 'o') && !hasArg(args, "--output", "--compress-program")
	case "ps", "pgrep", "pidof":
		return true
	case "top":
		return hasShortFlag(args, 'b')
	case "find":
		return !hasArg(args, "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls")
	case "journalctl":
		return !hasArgPrefix(args, "--vacuum") && !hasArg(args, "--vacuum-size", "--vacuum-time", "--vacuum-files",
			"--rotate", "--flush", "--sync", "--relinquish-var", "--smart-relinquish-var", "--setup-keys", "--update-catalog",
			"--cursor-file")
	case "systemctl":
		switch firstOperand(args) {
		case "status", "is-active", "is-enabled", "is-failed", "list-units", "list-unit-files", "list-timers", "list-sockets", "show", "cat":
			return true
		}
	case "service":
		ops := nonOptions(args)
		return len(ops) == 2 && ops[1] == "status"
	case "docker", "podman":
		switch firstOperand(args) {
		case "ps", "images", "logs", "inspect", "version", "info", "top":
			return true
		case "stats":
			return hasArg(args, "--no-stream")
		}
	case "git":
		// Global options (-c, -C, --exec-path, ...) come before the
		// subcommand and can run programs, so the subcommand must be first.
		if len(args) == 0 || hasArgPrefix(args, "--output", "--ext-diff", "--upload-pack", "--exec") {
			return false
		}
		switch args[0] {
		case "status", "log", "diff", "show", "rev-parse", "describe", "shortlog", "blame", "ls-files":
			return true
		case "branch", "tag", "remote":
			for _, a := range args[1:] {
				switch a {
				case "-v", "-vv", "-a", "-r", "-l", "--list":
				default:
					return false
				}
			}
			return true
		}
	case "ip":
		return readOnlyIP(args)
	}
	return false
}

// ipObjects are the ip objects whose show/list output is read-only.
var ipObjects = map[string]bool{
	"a": true, "addr": true, "address": true, "l": true, "link": true, "r": true, "ro": true, "route": true,
	"n": true, "neigh": true, "neighbor": true, "neighbour": true, "ru": true, "rule": true,
	"maddr": true, "maddress": true, "mr": true, "mroute": true, "tunnel": true, "ntable": true, "netconf": true,
}

// ipOptions are the global options that only change the output format.
// -batch, -force and -netns are not here: -batch runs every command in a
// file, which the classifier cannot see.
var ipOptions = map[string]bool{
	"-4": true, "-6": true, "-0": true, "-s": true, "-stats": true, "-statistics": true, "-d": true, "-details": true,
	"-br": true, "-brief": true, "-c": true, "-color": true, "-j": true, "-json": true, "-p": true, "-pretty": true,
	"-o": true, "-oneline": true, "-h": true, "-human": true, "-human-readable": true, "-r": true, "-resolve": true,
}

// readOnlyIP accepts `ip [format options] OBJECT [show|list|get ...]`. Verbs
// are matched in full because ip accepts abbreviations (`ip r f` is route
// flush), so anything else is not Low.
func readOnlyIP(args []string) bool {
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		if args[i] == "-f" || args[i] == "-family" {
			i++
			continue
		}
		if !ipOptions[args[i]] {
			return false
		}
	}
	if i >= len(args) || !ipObjects[args[i]] {
		return false
	}
	rest := args[i+1:]
	if len(rest) == 0 {
		return true
	}
	switch rest[0] {
	case "show", "list", "lst", "get":
		return true
	}
	return false
}

// dateSetsClock reports -s in a short option cluster (-s, -us) and any
// operand that is not a +FORMAT (date MMDDhhmm[[CC]YY] sets the clock).
// -d, -f and -r take the rest of the cluster, or the next word, as their
// value; -I takes only the rest of the cluster.
func dateSetsClock(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			for _, op := range args[i+1:] {
				if !strings.HasPrefix(op, "+") {
					return true
				}
			}
			return false
		}
		if strings.HasPrefix(a, "--") {
			key, _, hasValue := strings.Cut(a, "=")
			if !hasValue && len(key) > 2 {
				for _, v := range []string{"--date", "--file", "--reference"} {
					if strings.HasPrefix(v, key) {
						i++
						break
					}
				}
			}
			continue
		}
		if len(a) < 2 || a[0] != '-' {
			if !strings.HasPrefix(a, "+") {
				return true
			}
			continue
		}
		for j := 1; j < len(a); j++ {
			c := a[j]
			if c == 's' {
				return true
			}
			if c == 'I' {
				break
			}
			if strings.IndexByte("dfr", c) >= 0 {
				if j == len(a)-1 {
					i++
				}
				break
			}
		}
	}
	return false
}

func nonOptions(args []string) []string {
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return out
}
