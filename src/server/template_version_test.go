package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/config"
	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/database"
)

func TestPrepareSpecVersionRequiresResetLockBeforeMutation(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverPath := filepath.Join(configDir, "server.yml")
	original := []byte("server:\n  spec_version: \"202501010000\"\n  address: private\n")
	if err := os.WriteFile(serverPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	lockErr := errors.New("already running")
	reset, recorded, err := prepareSpecVersionWithResetLock(configDir, filepath.Join(t.TempDir(), "db"), "sqlite", "", "", servercache.Config{}, func() error {
		return lockErr
	})
	if reset || recorded != "202501010000" || !errors.Is(err, lockErr) {
		t.Fatalf("prepare reset = (%t, %q, %v), want blocked before mutation", reset, recorded, err)
	}
	contents, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != string(original) {
		t.Fatalf("configuration changed before reset lock: %q", contents)
	}
	if _, err := os.Lstat(filepath.Join(configDir, "secrets.yml")); !os.IsNotExist(err) {
		t.Fatalf("secrets file was written before reset lock: %v", err)
	}
}

func TestAppResetBuildConfigurationMatchesSpec(t *testing.T) {
	specification, err := os.ReadFile(filepath.Join("..", "..", "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(specification), "\n", 2)
	if len(lines) == 0 || !strings.HasSuffix(lines[0], currentSpecVersion) {
		t.Fatalf("currentSpecVersion %q disagrees with AI.md title %q", currentSpecVersion, lines[0])
	}
	contents, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(contents)
	resetEnabledLines := strings.Count(text, "app_reset: true")
	if AppReset && resetEnabledLines != 1 || !AppReset && resetEnabledLines != 0 {
		t.Fatalf("AppReset = %t disagrees with SPEC.md", AppReset)
	}
	cutoffLine := "reset_cutoff: " + AppResetCutoff
	if strings.Count(text, cutoffLine) != 1 {
		t.Fatalf("AppResetCutoff %q disagrees with SPEC.md", AppResetCutoff)
	}
	if _, err := time.Parse("200601021504", AppResetCutoff); err != nil {
		t.Fatalf("AppResetCutoff %q is not a twelve-digit timestamp: %v", AppResetCutoff, err)
	}
	if AppResetFloor == "" {
		if strings.Contains(text, "reset_floor:") {
			t.Fatal("AppResetFloor is empty but SPEC.md sets reset_floor")
		}
	} else {
		floorLine := "reset_floor: " + AppResetFloor
		if strings.Count(text, floorLine) != 1 {
			t.Fatalf("AppResetFloor %q disagrees with SPEC.md", AppResetFloor)
		}
		if _, err := time.Parse("200601021504", AppResetFloor); err != nil {
			t.Fatalf("AppResetFloor %q is not a twelve-digit timestamp: %v", AppResetFloor, err)
		}
	}
}

func TestPrepareSpecVersionResetsOutdatedLocalInstall(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	databaseDir := filepath.Join(root, "data", "db")
	if err := os.MkdirAll(filepath.Join(configDir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(databaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \"202501010000\"\ndb:\n  driver: sqlite\n  url: ${DATABASE_URL}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetServerState(context.Background(), "spec_version", "202501010000"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.d", "10-test.yml"), []byte("server:\n  port: 9000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reset, recorded, err := prepareSpecVersion(configDir, databaseDir, "sqlite", "", "", servercache.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !reset || recorded != "202501010000" {
		t.Fatalf("reset = %v, recorded = %q", reset, recorded)
	}
	for _, path := range []string{filepath.Join(configDir, "server.d")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("reset path remains: %s (err %v)", path, err)
		}
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	version, _, _, versionErr := readSpecVersion(configDir)
	if err != nil || versionErr != nil || !strings.Contains(string(contents), "${DATABASE_URL}") || version != requiredSpecVersion() {
		t.Fatalf("reset configuration did not preserve connection settings and final version: %q, err %v", contents, err)
	}
	store, err = database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, found, err := store.GetServerState(context.Background(), "spec_version"); err != nil || found {
		t.Fatalf("reset retained database marker: found %v, err %v", found, err)
	}
}

func TestPrepareSpecVersionKeepsCurrentInstall(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \""+requiredSpecVersion()+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reset, _, err := prepareSpecVersion(configDir, filepath.Join(root, "data", "db"), "sqlite", "", "", servercache.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if reset {
		t.Fatal("current install was reset")
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatalf("current configuration was removed: %v", err)
	}
}

func TestPrepareSpecVersionKeepsCurrentExternalDatabaseWhenNodeIsStale(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	databasePath := filepath.Join(root, "external", "server.db")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \"202501010000\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetServerState(context.Background(), "spec_version", requiredSpecVersion()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reset, _, err := prepareSpecVersion(configDir, filepath.Dir(databasePath), "sqlite", databasePath, "", servercache.Config{})
	if err != nil || !reset {
		t.Fatalf("stale node reset = %v, err %v", reset, err)
	}
	store, err = database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if version, found, err := store.GetServerState(context.Background(), "spec_version"); err != nil || !found || version != requiredSpecVersion() {
		t.Fatalf("current external database marker = %q, found %v, err %v", version, found, err)
	}
}

func TestPrepareSpecVersionLeavesExternalDatabaseDirectoryUntouchedWhenNodeIsStale(t *testing.T) {
	runDir := migrationTestRunDir(t)
	configDir := filepath.Join(runDir, "config")
	dataDir := filepath.Join(runDir, "casapps", "casai", "data")
	databaseDir := filepath.Join(dataDir, "db")
	databasePath := filepath.Join(databaseDir, "server.db")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(databaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \"202501010000\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetServerState(context.Background(), "spec_version", requiredSpecVersion()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	otherFile := filepath.Join(databaseDir, "stale-backup.db")
	if err := os.WriteFile(otherFile, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	reset, _, err := prepareSpecVersion(configDir, databaseDir, "sqlite", databasePath, "", servercache.Config{}, config.Directories{Data: dataDir})
	if err != nil || !reset {
		t.Fatalf("stale node reset = (%v, %v), want true without error", reset, err)
	}
	if _, err := os.Stat(databasePath); err != nil {
		t.Fatalf("current SQLite database was removed: %v", err)
	}
	if _, err := os.Stat(otherFile); err != nil {
		t.Fatalf("external configured database directory was changed: %v", err)
	}
	store, err = database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if version, found, err := store.GetServerState(context.Background(), "spec_version"); err != nil || !found || version != requiredSpecVersion() {
		t.Fatalf("preserved SQLite marker = %q, found %v, err %v", version, found, err)
	}
}

func TestResetTemplateFilesPreservesInitOnlyConnectionEnvironment(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("DATABASE_URL", "libsql://db.example.test?authToken=connection-secret")
	if err := resetTemplateFiles(configDir); err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(server), "libsql://db.example.test") || strings.Contains(string(server), "connection-secret") {
		t.Fatalf("server.yml did not preserve a sanitized database URL: %s", server)
	}
	if !strings.Contains(string(secrets), "connection-secret") {
		t.Fatalf("secrets.yml did not preserve the database token: %s", secrets)
	}
}

func TestPrepareSpecVersionBlocksOutdatedRemoteReset(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: 202501010000\ndb:\n  driver: libsql\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reset, _, err := prepareSpecVersion(configDir, filepath.Join(t.TempDir(), "db"), "libsql", "libsql://example.invalid", "test-token", servercache.Config{})
	if err == nil || reset {
		t.Fatalf("remote reset result = (%v, %v), want blocked", reset, err)
	}
	if _, statErr := os.Stat(filepath.Join(configDir, "server.yml")); statErr != nil {
		t.Fatalf("remote config was changed: %v", statErr)
	}
}

func TestEnsureSpecVersionRecordsConfigAndDatabase(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(root, "data", "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := ensureSpecVersion(configDir, store); err != nil {
		t.Fatal(err)
	}
	configVersion, exists, recorded, err := readSpecVersion(configDir)
	if err != nil || !exists || !recorded || configVersion != requiredSpecVersion() {
		t.Fatalf("configuration specification version = %q, exists %v, recorded %v, err %v", configVersion, exists, recorded, err)
	}
	row, found, err := store.GetServerState(context.Background(), "spec_version")
	if err != nil || !found || row != requiredSpecVersion() {
		t.Fatalf("database specification version = %q, found %v, err %v", row, found, err)
	}
	reset, _, err := prepareSpecVersion(configDir, filepath.Join(root, "data"), "sqlite", "", "", servercache.Config{})
	if err != nil || reset {
		t.Fatalf("current installation cutoff check = reset %v, err %v", reset, err)
	}
}

func TestPrepareSpecVersionPreservesFirstRunConfiguration(t *testing.T) {
	configDir := t.TempDir()
	path := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: 64000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reset, recorded, err := prepareSpecVersion(configDir, filepath.Join(t.TempDir(), "db"), "sqlite", "", "", servercache.Config{})
	if err != nil || reset || recorded != "" {
		t.Fatalf("first-run template check = reset %v, recorded %q, err %v", reset, recorded, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("first-run configuration was removed: %v", err)
	}
}

func TestWipeDirectoryContentsPreservesLinkedApplicationDirectory(t *testing.T) {
	runDir := migrationTestRunDir(t)
	target := filepath.Join(runDir, "linked-target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kept.txt", "unlisted.txt"} {
		if err := os.WriteFile(filepath.Join(target, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.Join(runDir, "linked-app-dir")
	if err := os.Symlink(target, linked); err != nil {
		t.Fatal(err)
	}
	remaining, err := wipeDirectoryContents(linked, map[string]bool{"kept.txt": true})
	if err != nil || !remaining {
		t.Fatalf("wipe linked directory = (%v, %v), want unlisted content retained", remaining, err)
	}
	if info, err := os.Lstat(linked); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("application directory link was replaced: info %v, err %v", info, err)
	}
	for _, name := range []string{"kept.txt", "unlisted.txt"} {
		if _, err := os.Stat(filepath.Join(target, name)); err != nil {
			t.Fatalf("linked directory entry %q was removed: %v", name, err)
		}
	}
}

func TestRemoveLinkedDatabaseFilesPreservesLinkAndDeletesTargetJournals(t *testing.T) {
	runDir := migrationTestRunDir(t)
	targetDir := filepath.Join(runDir, "external-db")
	linkedDir := filepath.Join(runDir, "db")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "server.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.WriteFile(filepath.Join(targetDir, "server.db")+suffix, []byte("journal"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(targetDir, linkedDir); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(linkedDir, "server.db")
	if err := removeLinkedDatabaseFiles(databasePath, linkedDir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(linkedDir); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("database directory link was replaced: info %v, err %v", info, err)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(filepath.Join(targetDir, "server.db") + suffix); !os.IsNotExist(err) {
			t.Fatalf("database target %q remains: %v", suffix, err)
		}
	}
}

func TestResetTemplateFilesRewritesLinkedConfigurationTargets(t *testing.T) {
	runDir := migrationTestRunDir(t)
	configDir := filepath.Join(runDir, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	serverTarget := filepath.Join(runDir, "server-target.yml")
	secretsTarget := filepath.Join(runDir, "secrets-target.yml")
	if err := os.WriteFile(serverTarget, []byte("server:\n  port: 9000\ndb:\n  driver: sqlite\n  url: /srv/casai/server.db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretsTarget, []byte("db:\n  token: old-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	serverLink := filepath.Join(configDir, "server.yml")
	secretsLink := filepath.Join(configDir, "secrets.yml")
	if err := os.Symlink(serverTarget, serverLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretsTarget, secretsLink); err != nil {
		t.Fatal(err)
	}
	if err := resetTemplateFiles(configDir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{serverLink, secretsLink} {
		if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("configuration link %q was replaced: info %v, err %v", path, info, err)
		}
	}
	server, err := os.ReadFile(serverTarget)
	if err != nil || strings.Contains(string(server), "port:") || !strings.Contains(string(server), "server:\n    spec_version: 0") || !strings.Contains(string(server), "url: /srv/casai/server.db") {
		t.Fatalf("linked server target = %q, err %v", server, err)
	}
	secrets, err := os.ReadFile(secretsTarget)
	if err != nil || !strings.Contains(string(secrets), "old-token") {
		t.Fatalf("linked secrets target = %q, err %v", secrets, err)
	}
}

func TestResetTemplateFilesMovesCredentialDatabaseURLToSecrets(t *testing.T) {
	runDir := migrationTestRunDir(t)
	configDir := filepath.Join(runDir, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databaseURL := "libsql://db.example.test?authToken=private-token"
	configuration := "db:\n  driver: libsql\n  url: " + databaseURL + "\n"
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(configuration), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := resetTemplateFiles(configDir); err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil || strings.Contains(string(server), "private-token") || strings.Contains(string(server), "authToken") {
		t.Fatalf("server.yml retained a database URL credential: %q, err %v", server, err)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil || !strings.Contains(string(secrets), databaseURL) {
		t.Fatalf("secrets.yml did not retain the credential URL: %q, err %v", secrets, err)
	}
}

func TestPrepareSpecVersionResetsWhenLocalDatabaseMarkerIsMissing(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	databaseDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \""+requiredSpecVersion()+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(databaseDir, "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reset, _, err := prepareSpecVersion(configDir, databaseDir, "sqlite", "", "", servercache.Config{})
	if err != nil || !reset {
		t.Fatalf("missing database marker cutoff check = reset %v, err %v", reset, err)
	}
	if _, err := os.Stat(filepath.Join(databaseDir, "server.db")); err != nil {
		t.Fatalf("SQLite database file was not retained after table reset: %v", err)
	}
	store, err = database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(databaseDir, "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if _, found, err := store.GetServerState(context.Background(), "spec_version"); err != nil || found {
		t.Fatalf("SQLite database marker survived reset: found %v, err %v", found, err)
	}
}

func TestResetDatabaseDirectoryKeepsMatchCurrentDatabaseState(t *testing.T) {
	runDir := migrationTestRunDir(t)
	databaseDir := filepath.Join(runDir, "db")
	if err := os.MkdirAll(databaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(databaseDir, "server.db")
	for _, name := range []string{"server.db", "server.db-wal", "server.db-shm", "server.db-journal", "users.db", "obsolete.db"} {
		if err := os.WriteFile(filepath.Join(databaseDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := wipeDirectoryContents(databaseDir, resetDatabaseDirectoryKeeps(databasePath, databaseDir, false)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server.db", "server.db-wal", "server.db-shm", "server.db-journal", "users.db"} {
		if _, err := os.Stat(filepath.Join(databaseDir, name)); err != nil {
			t.Fatalf("current database file %q was removed: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(databaseDir, "obsolete.db")); !os.IsNotExist(err) {
		t.Fatalf("unlisted database file remains: %v", err)
	}
}
