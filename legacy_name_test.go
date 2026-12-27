package main

// Tests for the v1.05 compatibility with the v1.04 name ssh-gete
// (legacy_name.go). "ssh-gete" / "SSH_GETE_" appear here on purpose.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// unsetEnv removes name for the test and restores it afterwards.
func unsetEnv(t *testing.T, name string) {
	t.Helper()
	t.Setenv(name, "")
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}

func TestApplyLegacyEnvCopiesOnlyUnsetNames(t *testing.T) {
	t.Setenv("SSH_GETE_COMPAT_A", "old-a")
	unsetEnv(t, "SSH_GATE_COMPAT_A")
	t.Setenv("SSH_GETE_COMPAT_B", "old-b")
	t.Setenv("SSH_GATE_COMPAT_B", "new-b")
	t.Setenv("SSH_GETE_COMPAT_C", "old-c")
	t.Setenv("SSH_GATE_COMPAT_C", "") // set but empty still wins
	t.Setenv("SSH_GETE_", "bare prefix is ignored")
	unsetEnv(t, "SSH_GATE_")

	applied := applyLegacyEnv()
	if got := os.Getenv("SSH_GATE_COMPAT_A"); got != "old-a" {
		t.Fatalf("A = %q", got)
	}
	if got := os.Getenv("SSH_GATE_COMPAT_B"); got != "new-b" {
		t.Fatalf("B = %q (the new name must win)", got)
	}
	if got, ok := os.LookupEnv("SSH_GATE_COMPAT_C"); !ok || got != "" {
		t.Fatalf("C = %q %v", got, ok)
	}
	if _, ok := os.LookupEnv("SSH_GATE_"); ok {
		t.Fatal("the bare prefix was copied")
	}
	if len(applied) != 1 || applied[0] != "SSH_GATE_COMPAT_A" {
		t.Fatalf("applied = %v", applied)
	}
	// The old variable stays (child processes, mcp.tokenEnv naming it).
	if os.Getenv("SSH_GETE_COMPAT_A") != "old-a" {
		t.Fatal("the old variable was removed")
	}
}

func TestApplyLegacyEnvKnownVariables(t *testing.T) {
	for _, suffix := range []string{"TOKEN", "CONFIG_DIR", "CONFIG", "MCP_ADDR", "KEYRING", "KEYRING_SERVICE", "NO_SEED", "STRICT_HOSTKEY"} {
		t.Setenv("SSH_GETE_"+suffix, "v-"+suffix)
		unsetEnv(t, "SSH_GATE_"+suffix)
	}
	applyLegacyEnv()
	for _, suffix := range []string{"TOKEN", "CONFIG_DIR", "CONFIG", "MCP_ADDR", "KEYRING", "KEYRING_SERVICE", "NO_SEED", "STRICT_HOSTKEY"} {
		if got := os.Getenv("SSH_GATE_" + suffix); got != "v-"+suffix {
			t.Fatalf("SSH_GATE_%s = %q", suffix, got)
		}
	}
}

func TestApplyConfigEnvAcceptsLegacyTokenEnvName(t *testing.T) {
	unsetEnv(t, "SSH_GETE_TOKEN")
	t.Setenv("SSH_GATE_TOKEN", "tok-new")
	c := &FileConfig{MCP: &MCPConfig{TokenEnv: "SSH_GETE_TOKEN"}}
	if err := applyConfigEnv(c); err != nil {
		t.Fatalf("tokenEnv SSH_GETE_TOKEN with SSH_GATE_TOKEN set: %v", err)
	}
	if os.Getenv("SSH_GATE_TOKEN") != "tok-new" {
		t.Fatal("token changed")
	}
	// Old variable set: it is what the config names, so it is used.
	t.Setenv("SSH_GETE_TOKEN", "tok-old")
	if err := applyConfigEnv(c); err != nil || os.Getenv("SSH_GATE_TOKEN") != "tok-old" {
		t.Fatalf("err=%v token=%q", err, os.Getenv("SSH_GATE_TOKEN"))
	}
	// Neither set: still an error.
	unsetEnv(t, "SSH_GETE_TOKEN")
	unsetEnv(t, "SSH_GATE_TOKEN")
	if err := applyConfigEnv(c); err == nil {
		t.Fatal("missing token env accepted")
	}
}

// makeLegacyStore creates a v1.04-style database dir/ssh-gete.sqlite with
// one connection, closed again.
func makeLegacyStore(t *testing.T, dir, name string) {
	t.Helper()
	s, err := openStore(filepath.Join(dir, legacyDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	conn := normalizeConnection(Connection{ID: newID(), Name: name, Host: "h.example", Port: 22, User: "u", Type: "SSH", AuthMethod: "agent"})
	if err := s.insertConnection(conn); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func connectionNames(t *testing.T, s *Store) []string {
	t.Helper()
	conns, err := s.loadConnections()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range conns {
		out = append(out, c.Name)
	}
	return out
}

func TestMigrateLegacyStoreSameDirectory(t *testing.T) {
	dir := t.TempDir()
	makeLegacyStore(t, dir, "legacy-conn")
	oldDB := filepath.Join(dir, legacyDBFileName)
	before, err := os.ReadFile(oldDB)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldDB+".bak-v5", []byte("backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := connectionNames(t, s); len(got) != 1 || got[0] != "legacy-conn" {
		t.Fatalf("connections = %v", got)
	}
	after, err := os.ReadFile(oldDB)
	if err != nil || string(after) != string(before) {
		t.Fatalf("the old database was changed or removed: %v", err)
	}
	// The plaintext backup is not duplicated; it stays under the old name
	// and is listed (and deletable) from there.
	if fileExists(filepath.Join(dir, dbFileName+".bak-v5")) {
		t.Fatal("the plaintext backup was copied")
	}
	if b, err := os.ReadFile(oldDB + ".bak-v5"); err != nil || string(b) != "backup" {
		t.Fatalf("old backup changed: %v", err)
	}
	if !fileExists(filepath.Join(dir, legacyMigratedMarker)) {
		t.Fatal("no migration marker")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Join(dir, dbFileName)); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("new database mode: %v %v", info.Mode(), err)
		}
	}
}

// legacyUserDirs points the per-user config location at a temporary
// directory with SSH_GATE_CONFIG_DIR unset, as in a normal GUI start.
func legacyUserDirs(t *testing.T) (current, legacy string) {
	t.Helper()
	root := t.TempDir()
	unsetEnv(t, "SSH_GATE_CONFIG_DIR")
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg"))
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	current, legacy = userDataDirs()
	if current == "" || !strings.HasPrefix(current, root) {
		t.Fatalf("user dirs not isolated: %q", current)
	}
	if appConfigDir() != current {
		t.Fatalf("appConfigDir = %q, want %q", appConfigDir(), current)
	}
	if filepath.Base(legacy) != "ssh-gete" && filepath.Base(legacy) != ".ssh-gete" {
		t.Fatalf("legacy dir = %q", legacy)
	}
	return current, legacy
}

func TestMigrateLegacyStoreFromOldUserDirectory(t *testing.T) {
	current, legacy := legacyUserDirs(t)
	if err := os.MkdirAll(filepath.Join(legacy, "adb-artifacts", "REQ-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	makeLegacyStore(t, legacy, "from-old-dir")
	files := map[string]string{
		"known_hosts":                  "host key\n",
		"admin-token":                  "sgadm_x\n",
		"secrets.json":                 "{}",
		"adb-artifacts/REQ-1/shot.png": "png",
	}
	// Plaintext backups stay in the old directory (listed from there).
	plaintext := []string{legacyDBFileName + ".bak-v4", legacyDBFileName + ".bak-v4-123", "connections.json.migrated"}
	for _, name := range plaintext {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte("pw"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A hot journal of the old instance lock must stay behind.
	if err := os.WriteFile(filepath.Join(legacy, legacyDBFileName+".lock-journal"), []byte("j"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(legacy, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Leftovers of an interrupted earlier copy must not pair with the new DB.
	if err := os.MkdirAll(current, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(current, dbFileName+"-wal"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := openStore(defaultDatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	if got := connectionNames(t, s); len(got) != 1 || got[0] != "from-old-dir" {
		t.Fatalf("connections = %v", got)
	}
	_ = s.Close()
	for name, body := range files {
		target := strings.Replace(name, legacyAppName+".", appName+".", 1)
		if b, err := os.ReadFile(filepath.Join(current, target)); err != nil || string(b) != body {
			t.Fatalf("%s -> %s: %q %v", name, target, b, err)
		}
		if b, err := os.ReadFile(filepath.Join(legacy, name)); err != nil || string(b) != body {
			t.Fatalf("old %s changed: %v", name, err)
		}
	}
	for _, name := range plaintext {
		if fileExists(filepath.Join(current, strings.Replace(name, legacyAppName+".", appName+".", 1))) {
			t.Fatalf("plaintext backup %s was copied", name)
		}
	}
	entries, err := os.ReadDir(current)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), legacyAppName) || strings.Contains(e.Name(), ".migrate-tmp") || e.Name() == legacyMigratedMarker || e.Name() == dbFileName+".lock-journal" || strings.Contains(e.Name(), ".bak-v") {
			t.Fatalf("unexpected file in the new directory: %s", e.Name())
		}
	}
	if !fileExists(filepath.Join(legacy, legacyDBFileName)) || !fileExists(filepath.Join(legacy, legacyMigratedMarker)) {
		t.Fatal("old database missing or no marker in the old directory")
	}

	// A second start with the new database does not copy again.
	if err := os.WriteFile(filepath.Join(legacy, "late-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(defaultDatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if fileExists(filepath.Join(current, "late-file")) {
		t.Fatal("copied again although the new database exists")
	}
}

func TestMigrateLegacyStoreNeverOverwritesNewDatabase(t *testing.T) {
	current, legacy := legacyUserDirs(t)
	makeLegacyStore(t, legacy, "old")
	if err := os.MkdirAll(current, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(filepath.Join(current, dbFileName+".tmp-create"))
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	// Make a real new database with its own connection.
	if err := os.Rename(filepath.Join(current, dbFileName+".tmp-create"), filepath.Join(current, dbFileName)); err != nil {
		t.Fatal(err)
	}
	s, err = openStore(defaultDatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := connectionNames(t, s); len(got) != 0 {
		t.Fatalf("the existing new database was replaced: %v", got)
	}
	if fileExists(filepath.Join(legacy, legacyMigratedMarker)) {
		t.Fatal("marker written without a copy")
	}
}

func TestMigrateLegacyStoreRefusesWhileOldInstanceRuns(t *testing.T) {
	t.Run("gui store lock", func(t *testing.T) {
		current, legacy := legacyUserDirs(t)
		makeLegacyStore(t, legacy, "old")
		held, err := acquireStoreLock(filepath.Join(legacy, legacyDBFileName)) // a running v1.04 GUI
		if err != nil {
			t.Fatal(err)
		}
		_, err = openStore(defaultDatabasePath())
		if !errors.Is(err, errLegacyInUse) {
			t.Fatalf("err = %v, want errLegacyInUse", err)
		}
		if fileExists(filepath.Join(current, dbFileName)) {
			t.Fatal("a new database was created while the old one is in use")
		}
		_ = held.Close()
		s, err := openStore(defaultDatabasePath())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if got := connectionNames(t, s); len(got) != 1 {
			t.Fatalf("after the old instance quit: %v", got)
		}
	})
	t.Run("headless instance lock", func(t *testing.T) {
		current, legacy := legacyUserDirs(t)
		makeLegacyStore(t, legacy, "old")
		release, err := acquireInstanceLockFile(filepath.Join(legacy, legacyLockName)) // a running v1.04 headless
		if err != nil {
			t.Fatal(err)
		}
		_, err = openStore(defaultDatabasePath())
		release()
		if !errors.Is(err, errLegacyInUse) {
			t.Fatalf("err = %v, want errLegacyInUse", err)
		}
		if fileExists(filepath.Join(current, dbFileName)) {
			t.Fatal("a new database was created while the old one is in use")
		}
	})
}

func TestMigrateLegacyStoreMarkerStopsSecondCopy(t *testing.T) {
	dir := t.TempDir()
	makeLegacyStore(t, dir, "old")
	if err := os.WriteFile(filepath.Join(dir, legacyMigratedMarker), []byte("done"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openStore(filepath.Join(dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := connectionNames(t, s); len(got) != 0 {
		t.Fatalf("copied despite the marker: %v", got)
	}
}

func TestMigrateLegacyStoreOnlyFromDefaultUserDir(t *testing.T) {
	// An explicit SSH_GATE_CONFIG_DIR never pulls in the per-user old dir.
	_, legacy := legacyUserDirs(t)
	makeLegacyStore(t, legacy, "old")
	explicit := t.TempDir()
	t.Setenv("SSH_GATE_CONFIG_DIR", explicit)
	s, err := openStore(defaultDatabasePath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := connectionNames(t, s); len(got) != 0 {
		t.Fatalf("copied into an explicit directory: %v", got)
	}
}

func TestResolveDataDirLegacyFallback(t *testing.T) {
	root := t.TempDir()
	newDir := filepath.Join(root, "ssh-gate")
	oldDir := filepath.Join(root, "ssh-gete")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	makeLegacyStore(t, oldDir, "old")

	// dataDir from the config file: the old directory is used in place.
	t.Setenv("SSH_GATE_CONFIG_DIR", "")
	got, err := resolveDataDir(CLIOptions{}, &FileConfig{DataDir: newDir})
	if err != nil {
		t.Fatal(err)
	}
	if got != oldDir {
		t.Fatalf("config dataDir: %q, want %q", got, oldDir)
	}
	if fileExists(newDir) {
		t.Fatal("the new directory was created although the old one is used")
	}

	// --data-dir is explicit: it wins (only a hint is logged).
	t.Setenv("SSH_GATE_CONFIG_DIR", "")
	got, err = resolveDataDir(CLIOptions{DataDir: newDir}, nil)
	if err != nil || got != newDir {
		t.Fatalf("--data-dir: %q %v", got, err)
	}
	// So does the environment.
	t.Setenv("SSH_GATE_CONFIG_DIR", newDir)
	got, err = resolveDataDir(CLIOptions{}, &FileConfig{DataDir: filepath.Join(root, "other")})
	if err != nil || got != newDir {
		t.Fatalf("env: %q %v", got, err)
	}

	// Once the new directory has a database, the config file's value is kept.
	t.Setenv("SSH_GATE_CONFIG_DIR", "")
	if err := os.WriteFile(filepath.Join(newDir, dbFileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = resolveDataDir(CLIOptions{}, &FileConfig{DataDir: newDir})
	if err != nil || got != newDir {
		t.Fatalf("new dir with a database: %q %v", got, err)
	}
}

func TestDataDirDatabasePath(t *testing.T) {
	dir := t.TempDir()
	if got := dataDirDatabasePath(dir); got != filepath.Join(dir, "ssh-gate.sqlite") {
		t.Fatalf("empty: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "ssh-gete.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDirDatabasePath(dir); got != filepath.Join(dir, "ssh-gete.sqlite") {
		t.Fatalf("legacy only: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "ssh-gate.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := dataDirDatabasePath(dir); got != filepath.Join(dir, "ssh-gate.sqlite") {
		t.Fatalf("both: %q", got)
	}
}

func TestLegacyPathHelpers(t *testing.T) {
	sep := string(filepath.Separator)
	cases := map[string]string{
		filepath.Join(sep+"var", "lib", "ssh-gate"):         filepath.Join(sep+"var", "lib", "ssh-gete"),
		filepath.Join(sep+"home", "u", ".ssh-gate"):         filepath.Join(sep+"home", "u", ".ssh-gete"),
		filepath.Join(sep + "data"):                         "",
		filepath.Join(sep+"etc", "ssh-gate", "config.yaml"): "",
		filepath.Join(sep+"srv", "ssh-gate-prod"):           "",
	}
	for in, want := range cases {
		if got := legacySiblingDir(in); got != want {
			t.Errorf("legacySiblingDir(%q) = %q, want %q", in, got, want)
		}
	}
	if got, want := legacyPathHint(filepath.Join(sep+"etc", "ssh-gate", "config.yaml")), filepath.Join(sep+"etc", "ssh-gete", "config.yaml"); got != want {
		t.Errorf("legacyPathHint = %q, want %q", got, want)
	}
	if got := legacyPathHint(filepath.Join(sep+"etc", "other", "config.yaml")); got != "" {
		t.Errorf("legacyPathHint(other) = %q", got)
	}
}

func TestLegacyConfigHint(t *testing.T) {
	root := t.TempDir()
	newPath := filepath.Join(root, "ssh-gate", "config.yaml")
	oldPath := filepath.Join(root, "ssh-gete", "config.yaml")
	if got := legacyConfigHint(newPath); got != "" {
		t.Fatalf("no old file: %q", got)
	}
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldPath, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := legacyConfigHint(newPath); !strings.Contains(got, oldPath) {
		t.Fatalf("hint = %q", got)
	}
}

func TestOSSecretStoreReadsLegacyService(t *testing.T) {
	k := newFakeKeyring()
	k.items["ssh-gete:conn/a/password"] = "old-secret"
	s := newOSSecretStoreWith(defaultKeyringService, k)
	s.legacyService = legacyServiceName
	ctx := context.Background()

	got, err := s.Get(ctx, "conn/a/password")
	if err != nil || got != "old-secret" {
		t.Fatalf("Get = %q %v", got, err)
	}
	if k.items["ssh-gate:conn/a/password"] != "old-secret" {
		t.Fatal("not copied to the new service")
	}
	if k.items["ssh-gete:conn/a/password"] != "old-secret" {
		t.Fatal("the old item was removed")
	}
	// The new service wins once it has a value.
	k.items["ssh-gate:conn/a/password"] = "new-secret"
	if got, err := s.Get(ctx, "conn/a/password"); err != nil || got != "new-secret" {
		t.Fatalf("Get after update = %q %v", got, err)
	}
	// Missing in both: not found.
	if _, err := s.Get(ctx, "conn/none/password"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("missing = %v", err)
	}
	// Delete removes both, so the old name cannot bring it back.
	if err := s.Delete(ctx, "conn/a/password"); err != nil {
		t.Fatal(err)
	}
	if _, ok := k.items["ssh-gete:conn/a/password"]; ok {
		t.Fatal("old item survived Delete")
	}
	if _, err := s.Get(ctx, "conn/a/password"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("after Delete = %v", err)
	}
	// Delete of an item only under the old name.
	k.items["ssh-gete:conn/b/password"] = "x"
	if err := s.Delete(ctx, "conn/b/password"); err != nil {
		t.Fatal(err)
	}
	if len(k.items) != 0 {
		t.Fatalf("items left: %v", k.items)
	}
}

func TestOSSecretStoreLegacyOnlyForDefaultService(t *testing.T) {
	if s := newOSSecretStore(defaultKeyringService).(*osSecretStore); s.legacyService != "ssh-gete" {
		t.Fatalf("default service legacy = %q", s.legacyService)
	}
	if s := newOSSecretStore("custom-svc").(*osSecretStore); s.legacyService != "" {
		t.Fatalf("custom service legacy = %q", s.legacyService)
	}
	if defaultKeyringService != "ssh-gate" || keyringServiceEnv != "SSH_GATE_KEYRING_SERVICE" {
		t.Fatal("renamed constants")
	}
}

func TestAdminLegacyCookieIsIgnored(t *testing.T) {
	for _, secure := range []bool{false, true} {
		f := newAuthFixture(t, secure, adminSessionPolicy{})
		w := f.login(f.token, "127.0.0.1")
		if w.Code != http.StatusNoContent {
			t.Fatalf("login = %d", w.Code)
		}
		c := sessionCookie(t, w)
		old := *c
		old.Name = strings.Replace(c.Name, "ssh-gate-admin", "ssh-gete-admin", 1)
		if old.Name == c.Name {
			t.Fatalf("cookie name %q", c.Name)
		}
		if got := f.protected("/api/x", &old); got.Code != http.StatusUnauthorized {
			t.Fatalf("secure=%v: v1.04 cookie name accepted: %d", secure, got.Code)
		}
		// A leftover old cookie does not get in the way of logging in again.
		if w := f.login(f.token, "127.0.0.1", &old); w.Code != http.StatusNoContent {
			t.Fatalf("login with an old cookie = %d", w.Code)
		}
	}
}

// A v1.04 process that crashed leaves committed rows only in the -wal file;
// the copy must carry it with the database.
func TestMigrateLegacyStoreKeepsWALContent(t *testing.T) {
	live := t.TempDir()
	s, err := openStore(filepath.Join(live, legacyDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatal(err)
	}
	conn := normalizeConnection(Connection{ID: newID(), Name: "only-in-wal", Host: "h", Port: 22, User: "u", Type: "SSH", AuthMethod: "agent"})
	if err := s.insertConnection(conn); err != nil {
		t.Fatal(err)
	}
	crashed := t.TempDir()
	walSeen := false
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(live, legacyDBFileName+suffix))
		if err != nil {
			t.Fatal(err)
		}
		if suffix == "-wal" && len(b) > 0 {
			walSeen = true
		}
		if err := os.WriteFile(filepath.Join(crashed, legacyDBFileName+suffix), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	if !walSeen {
		t.Skip("the row was checkpointed; nothing to prove")
	}
	ns, err := openStore(filepath.Join(crashed, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ns.Close()
	found := false
	for _, n := range connectionNames(t, ns) {
		found = found || n == "only-in-wal"
	}
	if !found {
		t.Fatal("the row in the -wal file was lost")
	}
}
