package main

// Tests for the committee findings on the v1.05 rename (legacy_name.go):
// the headless default directory, the order of the secrets backend, the
// plaintext backups of the old name, the v1.04 locks held while v1.05 runs,
// the exit code, and SSH_GETE_X shadowed by SSH_GATE_X. "ssh-gete" appears
// here on purpose.

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// migrate-gui-1 / migrate-lock-1 / migrate-headless-1 / security-1 / docs-1:
// headless on the per-user default (no --data-dir, env or dataDir) copies
// the v1.04 per-user directory although resolveDataDir exports
// SSH_GATE_CONFIG_DIR.
func TestHeadlessDefaultDirCopiesLegacyUserDir(t *testing.T) {
	current, legacy := legacyUserDirs(t)
	makeLegacyStore(t, legacy, "from-v104")
	if err := os.WriteFile(filepath.Join(legacy, "admin-token"), []byte("sgadm_old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, err := resolveDataDir(CLIOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dir != current || os.Getenv("SSH_GATE_CONFIG_DIR") != current {
		t.Fatalf("data dir %q env %q, want %q", dir, os.Getenv("SSH_GATE_CONFIG_DIR"), current)
	}
	// openStore alone (without the early copy) also finds it by path.
	s, err := openStore(filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	if got := connectionNames(t, s); len(got) != 1 || got[0] != "from-v104" {
		t.Fatalf("headless default: %v", got)
	}
	_ = s.Close()
	if b, err := os.ReadFile(filepath.Join(current, "admin-token")); err != nil || string(b) != "sgadm_old\n" {
		t.Fatalf("admin-token: %q %v", b, err)
	}
	// Then the GUI (SSH_GATE_CONFIG_DIR unset) sees the same data.
	unsetEnv(t, "SSH_GATE_CONFIG_DIR")
	s, err = openStore(defaultDatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := connectionNames(t, s); len(got) != 1 || got[0] != "from-v104" {
		t.Fatalf("GUI after headless: %v", got)
	}
}

// The same through runHeadlessWith, then the GUI path.
func TestRunHeadlessDefaultDirThenGUISameData(t *testing.T) {
	h := newHeadlessHarness(t)
	_, legacy := legacyUserDirs(t)
	makeLegacyStore(t, legacy, "from-v104")
	ctx, cancel := context.WithCancel(context.Background())
	done := h.run(ctx, CLIOptions{Headless: true})
	h.appMu.Lock()
	app := h.app
	h.appMu.Unlock()
	if got := connectionNames(t, app.store); len(got) != 1 || got[0] != "from-v104" {
		t.Fatalf("headless: %v", got)
	}
	cancel()
	if code := waitCode(t, done); code != exitOK {
		t.Fatalf("exit %d: %s", code, h.errOut.String())
	}
	unsetEnv(t, "SSH_GATE_CONFIG_DIR")
	s, err := openStore(defaultDatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := connectionNames(t, s); len(got) != 1 || got[0] != "from-v104" {
		t.Fatalf("GUI after headless: %v", got)
	}
}

// migrate-headless-2: the one-shot commands read the v1.04 per-user
// database while it is not copied yet.
func TestDataDirDatabasePathLegacyUserDir(t *testing.T) {
	current, legacy := legacyUserDirs(t)
	if got := dataDirDatabasePath(current); got != filepath.Join(current, dbFileName) {
		t.Fatalf("nothing: %q", got)
	}
	makeLegacyStore(t, legacy, "old")
	if got := dataDirDatabasePath(current); got != filepath.Join(legacy, legacyDBFileName) {
		t.Fatalf("legacy user dir: %q", got)
	}
	// Not for another directory.
	other := filepath.Join(t.TempDir(), "ssh-gate")
	if got := dataDirDatabasePath(other); got != filepath.Join(other, dbFileName) {
		t.Fatalf("other dir: %q", got)
	}
	// Not once migrated.
	if err := os.WriteFile(filepath.Join(legacy, legacyMigratedMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDirDatabasePath(current); got != filepath.Join(current, dbFileName) {
		t.Fatalf("after marker: %q", got)
	}
}

func TestRunHeadlessPrintMCPTokenReadsLegacyUserDir(t *testing.T) {
	h := newHeadlessHarness(t)
	_, legacy := legacyUserDirs(t)
	makeLegacyStore(t, legacy, "old")
	s, err := openStoreReadOnly(filepath.Join(legacy, legacyDBFileName))
	if err != nil || s == nil {
		t.Fatalf("open: %v", err)
	}
	_ = s.Close()
	// Hold the v1.04 GUI lock so the early copy cannot run: the command
	// still answers from the old database instead of failing.
	held, err := acquireStoreLock(filepath.Join(legacy, legacyDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	code := runHeadlessWith(context.Background(), CLIOptions{Headless: true, PrintMCPToken: true}, fstest.MapFS{}, h.deps)
	if strings.Contains(h.errOut.String(), "がありません") {
		t.Fatalf("looked for a missing database (exit %d): %s", code, h.errOut.String())
	}
}

// keyring-1: secrets.backend file on the default directory reads the
// copied secrets.json (the copy runs before the backend is opened), and a
// later Set keeps the old items.
func TestRunHeadlessFileSecretsAfterLegacyCopy(t *testing.T) {
	h := newHeadlessHarness(t)
	_, legacy := legacyUserDirs(t)
	makeLegacyStore(t, legacy, "old")
	old, err := newFileSecretStore(filepath.Join(legacy, defaultSecretFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Set(context.Background(), "conn/1/password", "pw-1"); err != nil {
		t.Fatal(err)
	}
	var store *fileSecretStore
	stop := errors.New("stop after selectSecrets")
	h.deps.selectSecrets = func(_ SecretsConfig, backend, dataDir string) (SecretStore, configSecretBinder, error) {
		fs, err := newFileSecretStore(secretFilePath("", dataDir))
		if err != nil {
			return nil, nil, err
		}
		store = fs
		return nil, nil, stop
	}
	code := runHeadlessWith(context.Background(), CLIOptions{Headless: true}, fstest.MapFS{}, h.deps)
	if code != exitUsage || store == nil {
		t.Fatalf("exit %d store %v: %s", code, store, h.errOut.String())
	}
	ctx := context.Background()
	if got, err := store.Get(ctx, "conn/1/password"); err != nil || got != "pw-1" {
		t.Fatalf("old secret: %q %v", got, err)
	}
	if err := store.Set(ctx, "conn/2/password", "pw-2"); err != nil {
		t.Fatal(err)
	}
	again, err := newFileSecretStore(store.path)
	if err != nil {
		t.Fatal(err)
	}
	for acct, want := range map[string]string{"conn/1/password": "pw-1", "conn/2/password": "pw-2"} {
		if got, err := again.Get(ctx, acct); err != nil || got != want {
			t.Fatalf("%s after Set: %q %v", acct, got, err)
		}
	}
}

// migrate-gui-2: the plaintext backups of the old name are listed and
// deleted; they are not duplicated by the copy.
func TestPlaintextBackupsIncludeLegacyName(t *testing.T) {
	t.Run("same directory", func(t *testing.T) {
		dir := t.TempDir()
		makeLegacyStore(t, dir, "old")
		bak := filepath.Join(dir, legacyDBFileName+".bak-v5")
		if err := os.WriteFile(bak, []byte("not a database"), 0o600); err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(dir, dbFileName)
		s, err := openStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		found, err := findPlaintextBackups(dbPath)
		if err != nil || len(found) != 1 || found[0].Path != bak {
			t.Fatalf("found %+v %v", found, err)
		}
		removed, err := removePlaintextBackups(dbPath, []string{bak})
		if err != nil || len(removed) != 1 || fileExists(bak) {
			t.Fatalf("removed %v %v", removed, err)
		}
	})
	t.Run("old user directory", func(t *testing.T) {
		current, legacy := legacyUserDirs(t)
		makeLegacyStore(t, legacy, "old")
		bak := filepath.Join(legacy, legacyDBFileName+".bak-v4")
		js := filepath.Join(legacy, "connections.json.migrated")
		for _, p := range []string{bak, js} {
			if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		dbPath := defaultDatabasePath()
		s, err := openStore(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if fileExists(filepath.Join(current, dbFileName+".bak-v4")) || fileExists(filepath.Join(current, "connections.json.migrated")) {
			t.Fatal("plaintext backups were copied")
		}
		app := &App{dbPath: dbPath, legacyConnections: filepath.Join(current, "connections.json")}
		found := app.PlaintextBackups()
		paths := map[string]bool{}
		for _, b := range found {
			paths[b.Path] = true
		}
		if !paths[bak] || !paths[js] || len(found) != 2 {
			t.Fatalf("found %+v", found)
		}
		if r := app.DeletePlaintextBackups([]string{bak, js}); !r.OK {
			t.Fatalf("delete: %+v", r)
		}
		if fileExists(bak) || fileExists(js) {
			t.Fatal("old-name backups survived the delete")
		}
	})
}

// rollback-1: while v1.05 has the data open, a v1.04 GUI or headless on
// the same directory cannot start.
func TestOpenStoreHoldsLegacyLocks(t *testing.T) {
	dir := t.TempDir()
	makeLegacyStore(t, dir, "old")
	s, err := openStore(filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	// v1.04 GUI: its store lock is ssh-gete.sqlite.lock.
	if db, err := acquireStoreLock(filepath.Join(dir, legacyDBFileName)); !errors.Is(err, errAnotherInstance) {
		if db != nil {
			_ = db.Close()
		}
		t.Fatalf("v1.04 GUI lock while v1.05 runs: %v", err)
	}
	// v1.04 headless: ssh-gete.lock.
	if rel, err := acquireInstanceLockFile(filepath.Join(dir, legacyLockName)); !errors.Is(err, errHeadlessLocked) {
		if rel != nil {
			rel()
		}
		t.Fatalf("v1.04 headless lock while v1.05 runs: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := acquireStoreLock(filepath.Join(dir, legacyDBFileName))
	if err != nil {
		t.Fatalf("after Close: %v", err)
	}
	_ = db.Close()
	rel, err := acquireInstanceLockFile(filepath.Join(dir, legacyLockName))
	if err != nil {
		t.Fatalf("after Close: %v", err)
	}
	rel()
	// Without a v1.04 database nothing of the old name is created.
	plain := t.TempDir()
	s, err = openStore(filepath.Join(plain, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	entries, _ := os.ReadDir(plain)
	for _, e := range entries {
		if strings.Contains(e.Name(), legacyAppName) {
			t.Fatalf("created %s", e.Name())
		}
	}
}

// rollback-1 (exit code): a v1.04 process on the data makes headless exit 3.
func TestRunHeadlessLegacyInUseExitsLocked(t *testing.T) {
	h := newHeadlessHarness(t)
	dir := os.Getenv("SSH_GATE_CONFIG_DIR")
	makeLegacyStore(t, dir, "old")
	held, err := acquireStoreLock(filepath.Join(dir, legacyDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	code := runHeadlessWith(context.Background(), CLIOptions{Headless: true}, fstest.MapFS{}, h.deps)
	if code != exitLocked {
		t.Fatalf("exit %d, want %d: %s", code, exitLocked, h.errOut.String())
	}
	if fileExists(filepath.Join(dir, dbFileName)) {
		t.Fatal("created a database while v1.04 holds the data")
	}
}

// env-1 / scope-2: SSH_GETE_X with SSH_GATE_X set to another value is
// reported by name (never the value); the new name wins.
func TestApplyLegacyEnvWarnsWhenShadowed(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	legacyEnvWarnOnce = sync.Once{}
	defer func() { legacyEnvWarnOnce = sync.Once{} }()

	t.Setenv("SSH_GATE_MCP_ADDR", "0.0.0.0:8787") // the image default
	t.Setenv("SSH_GETE_MCP_ADDR", "0.0.0.0:9000") // the v1.04 override
	t.Setenv("SSH_GATE_SAMEVAL_X", "same")
	t.Setenv("SSH_GETE_SAMEVAL_X", "same")
	applied := applyLegacyEnv()
	if os.Getenv("SSH_GATE_MCP_ADDR") != "0.0.0.0:8787" {
		t.Fatal("the new name must win")
	}
	for _, a := range applied {
		if a == "SSH_GATE_MCP_ADDR" {
			t.Fatal("reported as applied")
		}
	}
	out := buf.String()
	if !strings.Contains(out, "SSH_GETE_MCP_ADDR") || !strings.Contains(out, "SSH_GATE_MCP_ADDR") {
		t.Fatalf("no shadow warning: %q", out)
	}
	if strings.Contains(out, "9000") || strings.Contains(out, "8787") {
		t.Fatalf("value leaked into the log: %q", out)
	}
	if strings.Contains(out, "SAMEVAL") {
		t.Fatalf("warned about equal values: %q", out)
	}
}

// A same-directory ssh-gete.sqlite that was already migrated (MIGRATED
// marker, new database removed) is not handed to the one-shot commands.
func TestDataDirDatabasePathSameDirMarker(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, legacyDBFileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDirDatabasePath(dir); got != filepath.Join(dir, legacyDBFileName) {
		t.Fatalf("not migrated: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, legacyMigratedMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDirDatabasePath(dir); got != filepath.Join(dir, dbFileName) {
		t.Fatalf("after marker: %q", got)
	}
}
