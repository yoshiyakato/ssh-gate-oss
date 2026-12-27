package main

// Compatibility with the v1.04-and-earlier name (v1.05).
//
// Up to v1.04 everything inside the product was called "ssh-gete" (a typo of
// "gate"). v1.05 renames it to ssh-gate; this file keeps the data, settings
// and secrets of existing users working:
//
//   - environment variables: SSH_GETE_X is honoured when SSH_GATE_X is unset
//     (applyLegacyEnv, called first thing in main);
//   - data directory: the database ssh-gete.sqlite (in the same directory,
//     or in the per-user directory of the old name) is copied, never moved,
//     to ssh-gate.sqlite (migrateLegacyStore, from openStore);
//   - headless dataDir from the config file: a .../ssh-gate path with no
//     database falls back to the .../ssh-gete one that has it
//     (legacyDataDirFallback); flags and environment always win;
//   - OS keychain: an item missing under "ssh-gate" is read from "ssh-gete"
//     and copied over (osSecretStore.legacyService, secret_store.go).
//
// The old name appears only here, in the tests of this file and in the
// migration notes of the documents.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	legacyAppName     = "ssh-gete"
	legacyEnvPrefix   = "SSH_GETE_"
	currentEnvPrefix  = "SSH_GATE_"
	dbFileName        = appName + ".sqlite"
	legacyDBFileName  = legacyAppName + ".sqlite"
	instanceLockName  = appName + ".lock"
	legacyLockName    = legacyAppName + ".lock"
	legacyServiceName = legacyAppName
	// legacyMigratedMarker is written next to the old database once it has
	// been copied. Its presence stops a second copy (for example after the
	// user deleted the new database on purpose).
	legacyMigratedMarker = "MIGRATED-TO-ssh-gate.txt"
)

var legacyEnvWarnOnce sync.Once

// applyLegacyEnv copies every SSH_GETE_X of environ into SSH_GATE_X when
// SSH_GATE_X is not set (an SSH_GATE_X that is set, even to "", wins). It
// returns the new names it set, sorted, and logs one deprecation line.
func applyLegacyEnv() []string {
	var applied []string
	for _, kv := range os.Environ() {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, legacyEnvPrefix) || len(name) == len(legacyEnvPrefix) {
			continue
		}
		newName := currentEnvPrefix + strings.TrimPrefix(name, legacyEnvPrefix)
		if _, set := os.LookupEnv(newName); set {
			continue
		}
		if err := os.Setenv(newName, value); err != nil {
			continue
		}
		applied = append(applied, newName)
	}
	sort.Strings(applied)
	if len(applied) > 0 {
		legacyEnvWarnOnce.Do(func() {
			log.Printf("warning: %s* は旧名です。%s* に書き換えてください（今回は %s として読みました） / the %s* variables are deprecated; rename them to %s*",
				legacyEnvPrefix, currentEnvPrefix, strings.Join(applied, ", "), legacyEnvPrefix, currentEnvPrefix)
		})
	}
	return applied
}

// userDataDirs returns the per-user data directory of the current name and
// of the legacy name, ignoring SSH_GATE_CONFIG_DIR: os.UserConfigDir()/ssh-gate
// and .../ssh-gete, or ~/.ssh-gate and ~/.ssh-gete. Both are "" when there is
// no per-user location.
func userDataDirs() (current, legacy string) {
	if dir, err := os.UserConfigDir(); err == nil && filepath.IsAbs(dir) {
		return filepath.Join(dir, appName), filepath.Join(dir, legacyAppName)
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return filepath.Join(home, "."+appName), filepath.Join(home, "."+legacyAppName)
	}
	return "", ""
}

// legacySiblingDir maps .../ssh-gate to .../ssh-gete and .../.ssh-gate to
// .../.ssh-gete; other paths give "".
func legacySiblingDir(dir string) string {
	switch filepath.Base(dir) {
	case appName:
		return filepath.Join(filepath.Dir(dir), legacyAppName)
	case "." + appName:
		return filepath.Join(filepath.Dir(dir), "."+legacyAppName)
	}
	return ""
}

// legacyPathHint maps the first path element named ssh-gate (or .ssh-gate) to
// the legacy name, for "did you mean" hints (/etc/ssh-gate/config.yaml ->
// /etc/ssh-gete/config.yaml). "" when nothing changes.
func legacyPathHint(p string) string {
	clean := filepath.Clean(p)
	parts := strings.Split(clean, string(filepath.Separator))
	for i, part := range parts {
		switch part {
		case appName:
			parts[i] = legacyAppName
		case "." + appName:
			parts[i] = "." + legacyAppName
		default:
			continue
		}
		out := strings.Join(parts, string(filepath.Separator))
		if out == "" {
			return ""
		}
		return out
	}
	return ""
}

// dataDirDatabasePath is the database in dir for the one-shot headless
// commands (--print-mcp-token, --issue-agent-token, --set-admin-password,
// --check-config), which do not run the migration: ssh-gate.sqlite, or the
// v1.04 ssh-gete.sqlite while only that one exists.
func dataDirDatabasePath(dir string) string {
	current := filepath.Join(dir, dbFileName)
	if fileExists(current) {
		return current
	}
	if legacy := filepath.Join(dir, legacyDBFileName); fileExists(legacy) {
		return legacy
	}
	return current
}

// legacyDataDirFallback is resolveDataDir's rule for a data directory that
// came from the config file (not from --data-dir or the environment): a path
// named ssh-gate without a database is replaced by its ssh-gete sibling when
// that one holds a v1.04 database (system directories such as
// /var/lib/ssh-gete are used where they are, not moved). It returns dir
// unchanged otherwise.
func legacyDataDirFallback(dir string) string {
	if hasDatabase(dir) {
		return dir
	}
	old := legacySiblingDir(dir)
	if old == "" || !hasDatabase(old) {
		return dir
	}
	log.Printf("headless: %s にデータベースが無く、旧名の %s にあるため、そちらを使います。移すときは停止してから中身を %s へコピーし、dataDir を書き換えてください / using the v1.04 data directory %s", dir, old, dir, old)
	return old
}

// warnLegacyDataDir logs a hint when an explicit data directory has no
// database but its ssh-gete sibling has one (the explicit value still wins).
func warnLegacyDataDir(dir, source string) {
	if hasDatabase(dir) {
		return
	}
	if old := legacySiblingDir(dir); old != "" && hasDatabase(old) {
		log.Printf("headless: %s（%s）にはデータベースがありません。旧名の %s に v1.04 までのデータがあります。使うときは %s を指定してください / %s has no database but the v1.04 directory %s does",
			dir, source, old, old, dir, old)
	}
}

// legacyConfigHint: --config names a missing .../ssh-gate/... file whose
// v1.04 counterpart (.../ssh-gete/...) exists. The file is not read from the
// old place (the flag is explicit); the hint says where it is.
func legacyConfigHint(path string) string {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	old := legacyPathHint(path)
	if old == "" || !fileExists(old) {
		return ""
	}
	return fmt.Sprintf("旧名（v1.04 以前）の設定ファイル %s があります。--config %s を指定するか、%s へコピーしてください / the v1.04 config file %s exists", old, old, path, old)
}

func hasDatabase(dir string) bool {
	return fileExists(filepath.Join(dir, dbFileName)) || fileExists(filepath.Join(dir, legacyDBFileName))
}

// errLegacyInUse: a v1.04 (ssh-gete) instance still holds the old data.
var errLegacyInUse = errors.New("旧名（v1.04 以前）の ssh-gete が同じデータを使用中のため、データを引き継げません。ssh-gete を終了してから起動し直してください / A v1.04 (ssh-gete) instance is using the data to migrate; quit it and start again")

// legacyStoreSources lists the directories whose ssh-gete.sqlite may be
// copied to dbPath: the same directory first, then, when dbPath is the
// per-user default (SSH_GATE_CONFIG_DIR unset), the per-user directory of
// the legacy name.
func legacyStoreSources(dbPath string) []string {
	dir := filepath.Dir(dbPath)
	sources := []string{dir}
	if strings.TrimSpace(os.Getenv("SSH_GATE_CONFIG_DIR")) == "" {
		if current, legacy := userDataDirs(); current != "" && filepath.Clean(current) == filepath.Clean(dir) && legacy != "" {
			sources = append(sources, legacy)
		}
	}
	return sources
}

// migrateLegacyStore copies a v1.04 database to dbPath when dbPath does not
// exist yet. openStore calls it while it holds dbPath's own lock, so two
// v1.05 processes cannot copy at once. It never overwrites an existing
// database, never deletes or moves the old files, and refuses (errLegacyInUse)
// while a v1.04 process holds the old lock. It reports whether it copied.
func migrateLegacyStore(dbPath string) (bool, error) {
	if fileExists(dbPath) || filepath.Base(dbPath) != dbFileName {
		return false, nil
	}
	for _, src := range legacyStoreSources(dbPath) {
		oldDB := filepath.Join(src, legacyDBFileName)
		if !fileExists(oldDB) || fileExists(filepath.Join(src, legacyMigratedMarker)) {
			continue
		}
		if err := copyLegacyData(src, filepath.Dir(dbPath)); err != nil {
			return false, err
		}
		log.Printf("storage: 旧名のデータ %s を %s にコピーしました（元のファイルは残しています） / copied the v1.04 data %s to %s", oldDB, dbPath, oldDB, dbPath)
		return true, nil
	}
	return false, nil
}

// copyLegacyData copies src (a v1.04 data directory) into dst. When src and
// dst differ every regular file and directory is copied (known_hosts,
// admin-token, secrets.json, TLS files, adb-artifacts, ...) unless dst
// already has it; files named ssh-gete.* get the name ssh-gate.*. When they
// are the same directory only the ssh-gete.sqlite family is copied. The
// database itself is put in place last, so an interrupted copy leaves no
// ssh-gate.sqlite and the next start copies again.
func copyLegacyData(src, dst string) error {
	release, err := lockLegacyDir(src)
	if err != nil {
		return err
	}
	defer release()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	if err := restrictToOwner(dst); err != nil {
		log.Printf("restrict %s: %v", dst, err)
	}
	same := filepath.Clean(src) == filepath.Clean(dst)

	// The ssh-gate.sqlite-wal / -shm of a database that does not exist are
	// leftovers of an interrupted copy (or of nothing); never let them pair
	// with the database copied now.
	for _, suffix := range []string{"-wal", "-shm"} {
		p := filepath.Join(dst, dbFileName+suffix)
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if name == legacyDBFileName || skipLegacyEntry(name) {
			continue
		}
		isDBFamily := strings.HasPrefix(name, legacyDBFileName)
		if same && !isDBFamily {
			continue
		}
		target := name
		if strings.HasPrefix(name, legacyAppName+".") {
			target = appName + strings.TrimPrefix(name, legacyAppName)
		}
		if err := copyLegacyEntry(filepath.Join(src, name), filepath.Join(dst, target)); err != nil {
			return err
		}
	}
	if err := copyFileAtomic(filepath.Join(src, legacyDBFileName), filepath.Join(dst, dbFileName)); err != nil {
		return err
	}
	writeLegacyMarker(src, dst)
	return nil
}

// skipLegacyEntry: the lock files belong to the old process; the marker and
// half-finished copies are ours.
func skipLegacyEntry(name string) bool {
	switch name {
	case legacyLockName, legacyMigratedMarker:
		return true
	}
	// ssh-gete.sqlite.lock and its -journal / -wal.
	return strings.HasPrefix(name, legacyDBFileName+".lock") || strings.Contains(name, ".migrate-tmp")
}

// copyLegacyEntry copies a regular file or a directory tree; symlinks and
// other special files are skipped. An existing target is kept.
func copyLegacyEntry(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode().IsRegular():
		if _, err := os.Lstat(dst); err == nil {
			return nil
		}
		return copyFileAtomic(src, dst)
	case info.IsDir():
		if err := os.MkdirAll(dst, info.Mode().Perm()|0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyLegacyEntry(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	default:
		log.Printf("storage: 移行で %s を飛ばしました（通常のファイルではありません）", src)
		return nil
	}
}

// copyFileAtomic copies src to a temporary name next to dst and renames it
// into place, keeping src's permission bits (at most 0600 for the owner-only
// data). It fails rather than replace an existing dst.
func copyFileAtomic(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := dst + ".migrate-tmp"
	_ = os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()&0o700)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if _, serr := os.Lstat(dst); serr == nil {
		return fmt.Errorf("%s already exists", dst)
	}
	return os.Rename(tmp, dst)
}

// lockLegacyDir takes the v1.04 locks of src that exist (the GUI's
// ssh-gete.sqlite.lock and the headless ssh-gete.lock) for the time of the
// copy, so a running v1.04 process is never copied from mid-write.
func lockLegacyDir(src string) (func(), error) {
	var releases []func()
	release := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	if p := filepath.Join(src, legacyLockName); fileExists(p) {
		rel, err := acquireInstanceLockFile(p)
		if err != nil {
			if errors.Is(err, errHeadlessLocked) {
				return nil, fmt.Errorf("%w (%s)", errLegacyInUse, p)
			}
			return nil, err
		}
		releases = append(releases, rel)
	}
	if fileExists(filepath.Join(src, legacyDBFileName+".lock")) {
		db, err := acquireStoreLock(filepath.Join(src, legacyDBFileName))
		if err != nil {
			release()
			if errors.Is(err, errAnotherInstance) {
				return nil, fmt.Errorf("%w (%s)", errLegacyInUse, src)
			}
			return nil, err
		}
		releases = append(releases, func() { _ = db.Close() })
	}
	return release, nil
}

func writeLegacyMarker(src, dst string) {
	text := fmt.Sprintf("このディレクトリの ssh-gete.sqlite は v1.05 で %s にコピーしました。\n"+
		"元のファイルは消していません。v1.05 が動くことを確かめたら、このディレクトリの旧ファイルは消してかまいません。\n"+
		"v1.04 以前に戻すと、旧版はこのディレクトリの（コピーした時点の）データを使います。v1.05 で変えた内容は入りません。\n"+
		"このファイルがある間、v1.05 はここからもう一度コピーしません。\n\n"+
		"The v1.04 database ssh-gete.sqlite in this directory was copied to %s by ssh-gate v1.05.\n"+
		"Nothing here was deleted. Once v1.05 works, the old files may be removed.\n",
		filepath.Join(dst, dbFileName), filepath.Join(dst, dbFileName))
	p := filepath.Join(src, legacyMigratedMarker)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		log.Printf("storage: %s を書けません: %v", p, err)
	}
}
