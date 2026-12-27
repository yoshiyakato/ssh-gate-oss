package main

// A fake adb executable for the adb tests (phase8-adb.md §10). The test
// binary itself plays adb: TestMain calls runFakeADB when fakeADBEnv is set,
// so every OS runs the same fake without building a helper. The fake's
// devices, files and packages live in the directory named by fakeADBEnv;
// every invocation is appended to calls.log.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fakeADBEnv = "SSH_GATE_FAKE_ADB_DIR"

// fakeDevice is one attached device of the fake.
type fakeDevice struct {
	Serial string `json:"serial"`
	State  string `json:"state"`
	Model  string `json:"model"`
}

type fakeADBState struct {
	Devices []fakeDevice `json:"devices"`
	// Connectable are adb-over-TCP addresses `adb connect` accepts.
	Connectable []string `json:"connectable"`
	Logcat      []string `json:"logcat"`
	// ScreencapBytes is the PNG size screencap writes (default 64).
	ScreencapBytes int `json:"screencapBytes"`
	// ScreencapNotPNG makes screencap print text instead.
	ScreencapNotPNG bool `json:"screencapNotPNG"`
}

// fakeADB is a test's handle on the fake.
type fakeADB struct {
	t    *testing.T
	dir  string
	path string
}

// newFakeADB writes the state and points fakeADBEnv at it. The returned path
// is the adb_path to configure.
func newFakeADB(t *testing.T, devices ...fakeDevice) *fakeADB {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeADB{t: t, dir: dir, path: exe}
	f.setState(fakeADBState{Devices: devices, Logcat: []string{"I/one: first", "W/two: second", "E/three: third"}})
	t.Setenv(fakeADBEnv, dir)
	return f
}

func (f *fakeADB) setState(st fakeADBState) {
	f.t.Helper()
	data, _ := json.Marshal(st)
	if err := os.WriteFile(filepath.Join(f.dir, "state.json"), data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeADB) state() fakeADBState {
	var st fakeADBState
	data, _ := os.ReadFile(filepath.Join(f.dir, "state.json"))
	_ = json.Unmarshal(data, &st)
	return st
}

// putFile creates a file on the fake device.
func (f *fakeADB) putFile(serial, remote string, data []byte) {
	f.t.Helper()
	p := fakeRemotePath(f.dir, serial, remote)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeADB) readFile(serial, remote string) ([]byte, error) {
	return os.ReadFile(fakeRemotePath(f.dir, serial, remote))
}

// calls returns every invocation, as argument lists.
func (f *fakeADB) calls() [][]string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "calls.log"))
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var args []string
		if json.Unmarshal([]byte(line), &args) == nil {
			out = append(out, args)
		}
	}
	return out
}

// deviceCalls are the calls that addressed a device (-s ...), minus the
// probes (devices / connect).
func (f *fakeADB) deviceCalls() [][]string {
	var out [][]string
	for _, c := range f.calls() {
		if len(c) > 0 && c[0] == "-s" {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeADB) installed(serial string) []string {
	data, _ := os.ReadFile(filepath.Join(f.dir, "installed-"+serial))
	return strings.Fields(string(data))
}

func fakeRemotePath(dir, serial, remote string) string {
	return filepath.Join(dir, "fs", serial, filepath.FromSlash(strings.TrimPrefix(remote, "/")))
}

// fakePNG is a PNG signature padded to n bytes (the fake does not draw).
func fakePNG(n int) []byte {
	sig := []byte("\x89PNG\r\n\x1a\n")
	if n < len(sig) {
		n = len(sig)
	}
	out := make([]byte, n)
	copy(out, sig)
	for i := len(sig); i < n; i++ {
		out[i] = byte(i)
	}
	return out
}

// runFakeADB is the fake's main. It returns the exit status.
func runFakeADB(args []string, stdout, stderr io.Writer) int {
	dir := os.Getenv(fakeADBEnv)
	if line, err := json.Marshal(args); err == nil {
		if f, err := os.OpenFile(filepath.Join(dir, "calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, string(line))
			f.Close()
		}
	}
	var st fakeADBState
	data, _ := os.ReadFile(filepath.Join(dir, "state.json"))
	_ = json.Unmarshal(data, &st)
	save := func() {
		data, _ := json.Marshal(st)
		_ = os.WriteFile(filepath.Join(dir, "state.json"), data, 0o600)
	}

	serial := ""
	if len(args) >= 2 && args[0] == "-s" {
		serial, args = args[1], args[2:]
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "adb: no command")
		return 1
	}
	switch args[0] {
	case "devices":
		fmt.Fprintln(stdout, "List of devices attached")
		for i, d := range st.Devices {
			if d.State == "device" {
				fmt.Fprintf(stdout, "%s\tdevice usb:1-%d product:%s model:%s device:%s transport_id:%d\n", d.Serial, i+1, strings.ToLower(d.Model), d.Model, strings.ToLower(d.Model), i+1)
			} else {
				fmt.Fprintf(stdout, "%s\t%s usb:1-%d transport_id:%d\n", d.Serial, d.State, i+1, i+1)
			}
		}
		fmt.Fprintln(stdout)
		return 0
	case "connect":
		addr := args[1]
		for _, c := range st.Connectable {
			if c == addr {
				st.Devices = append(st.Devices, fakeDevice{Serial: addr, State: "device", Model: "NET"})
				save()
				fmt.Fprintf(stdout, "connected to %s\n", addr)
				return 0
			}
		}
		fmt.Fprintf(stdout, "failed to connect to '%s': Connection refused\n", addr)
		return 1
	}

	// Device commands: pick the device like adb does.
	var dev *fakeDevice
	if serial == "" {
		if len(st.Devices) > 1 {
			fmt.Fprintln(stderr, "adb: more than one device/emulator")
			return 1
		}
		if len(st.Devices) == 1 {
			dev = &st.Devices[0]
		}
	} else {
		for i := range st.Devices {
			if st.Devices[i].Serial == serial {
				dev = &st.Devices[i]
			}
		}
	}
	if dev == nil {
		fmt.Fprintf(stderr, "adb: device '%s' not found\n", serial)
		return 1
	}
	if dev.State != "device" {
		fmt.Fprintf(stderr, "adb: device %s\n", dev.State)
		return 1
	}
	remote := func(p string) string { return fakeRemotePath(dir, dev.Serial, p) }
	installedFile := filepath.Join(dir, "installed-"+dev.Serial)
	installed, _ := os.ReadFile(installedFile)
	packages := strings.Fields(string(installed))

	switch args[0] {
	case "shell":
		cmd := strings.Join(args[1:], " ")
		words := strings.Fields(cmd)
		switch {
		case len(words) == 0:
			fmt.Fprintln(stderr, "interactive shell not supported by the fake")
			return 1
		case words[0] == "echo":
			fmt.Fprintln(stdout, strings.Join(words[1:], " "))
		case cmd == "getprop ro.product.model":
			fmt.Fprintln(stdout, dev.Model)
		case cmd == "getprop ro.serialno":
			fmt.Fprintln(stdout, dev.Serial)
		case words[0] == "exit" && len(words) == 2:
			code, _ := strconv.Atoi(words[1])
			fmt.Fprintln(stderr, "exiting")
			return code
		case words[0] == "sleep" && len(words) == 2:
			secs, _ := strconv.ParseFloat(words[1], 64)
			time.Sleep(time.Duration(secs * float64(time.Second)))
		case words[0] == "stat" && len(words) == 4:
			p := strings.Trim(words[3], "'")
			info, err := os.Stat(remote(p))
			if err != nil {
				fmt.Fprintf(stderr, "stat: '%s': No such file or directory\n", p)
				return 1
			}
			if info.IsDir() {
				fmt.Fprintf(stdout, "4096:directory\n")
			} else {
				fmt.Fprintf(stdout, "%d:regular file\n", info.Size())
			}
		case cmd == "pm list packages":
			for _, p := range packages {
				fmt.Fprintln(stdout, "package:"+p)
			}
		default:
			fmt.Fprintf(stdout, "ran on %s: %s\n", dev.Serial, cmd)
		}
		return 0
	case "exec-out":
		if strings.Join(args[1:], " ") != "screencap -p" {
			fmt.Fprintln(stderr, "fake: unsupported exec-out")
			return 1
		}
		if st.ScreencapNotPNG {
			fmt.Fprintln(stdout, "not a png")
			return 0
		}
		n := st.ScreencapBytes
		if n == 0 {
			n = 64
		}
		_, _ = stdout.Write(fakePNG(n))
		return 0
	case "install":
		apk := args[len(args)-1]
		if !strings.HasSuffix(apk, ".apk") {
			fmt.Fprintln(stderr, "adb: filename doesn't end .apk")
			return 1
		}
		data, err := os.ReadFile(apk)
		if err != nil {
			fmt.Fprintf(stderr, "adb: failed to stat %s\n", apk)
			return 1
		}
		fmt.Fprintln(stdout, "Performing Streamed Install")
		if strings.HasPrefix(string(data), "BAD") {
			fmt.Fprintln(stderr, "adb: failed to install: Failure [INSTALL_FAILED_INVALID_APK]")
			return 1
		}
		pkg := strings.TrimSpace(strings.TrimPrefix(string(data), "APK:"))
		packages = append(packages, pkg)
		_ = os.WriteFile(installedFile, []byte(strings.Join(packages, "\n")), 0o600)
		fmt.Fprintln(stdout, "Success")
		return 0
	case "uninstall":
		pkg := args[len(args)-1]
		for i, p := range packages {
			if p == pkg {
				packages = append(packages[:i], packages[i+1:]...)
				_ = os.WriteFile(installedFile, []byte(strings.Join(packages, "\n")), 0o600)
				fmt.Fprintln(stdout, "Success")
				return 0
			}
		}
		fmt.Fprintln(stdout, "Failure [DELETE_FAILED_INTERNAL_ERROR]")
		return 1
	case "push":
		data, err := os.ReadFile(args[1])
		if err != nil {
			fmt.Fprintf(stderr, "adb: error: cannot stat '%s'\n", args[1])
			return 1
		}
		p := remote(args[2])
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: 1 file pushed, 0 skipped.\n", args[1])
		return 0
	case "pull":
		data, err := os.ReadFile(remote(args[1]))
		if err != nil {
			fmt.Fprintf(stderr, "adb: error: failed to stat remote object '%s'\n", args[1])
			return 1
		}
		if err := os.WriteFile(args[2], data, 0o600); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "%s: 1 file pulled, 0 skipped.\n", args[1])
		return 0
	case "logcat":
		n := len(st.Logcat)
		for i := 0; i < len(args)-1; i++ {
			if args[i] == "-t" {
				n, _ = strconv.Atoi(args[i+1])
			}
		}
		lines := st.Logcat
		if n < len(lines) {
			lines = lines[len(lines)-n:]
		}
		for _, l := range lines {
			fmt.Fprintln(stdout, l)
		}
		return 0
	}
	fmt.Fprintf(stderr, "fake adb: unknown command %q\n", args[0])
	return 1
}
