package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/casapps/casai/src/config"
	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/service"
)

func TestParseMaintenanceBackupCommand(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantAction string
		wantFile   string
		wantSSL    bool
		wantData   bool
		wantError  bool
	}{
		{name: "backup with selected content", args: []string{"--maintenance", "backup", "./archive.tar.gz", "--include-ssl", "--include-data"}, wantAction: "backup", wantFile: "./archive.tar.gz", wantSSL: true, wantData: true},
		{name: "default backup test", args: []string{"--maintenance", "backup", "test"}, wantAction: "test"},
		{name: "named restore with server paths", args: []string{"--server", "user", "--maintenance", "restore", "archive.tar.gz", "--config", "/etc/casai"}, wantAction: "restore", wantFile: "archive.tar.gz"},
		{name: "extra filename rejected", args: []string{"--maintenance", "restore", "one.tar.gz", "two.tar.gz"}, wantError: true},
		{name: "unknown maintenance command rejected", args: []string{"--maintenance", "unknown-command"}, wantError: true},
		{name: "disabled setup command rejected", args: []string{"--maintenance", "setup"}, wantError: true},
		{name: "disabled setup-token command rejected", args: []string{"--maintenance", "setup-token"}, wantError: true},
		{name: "explicit help", args: []string{"--maintenance", "--help"}, wantAction: "help"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseMaintenanceBackupCommand(test.args)
			if (err != nil) != test.wantError {
				t.Fatalf("parseMaintenanceBackupCommand() error = %v, wantError %t", err, test.wantError)
			}
			if err != nil {
				return
			}
			if got.action != test.wantAction || got.filename != test.wantFile || got.includeSSL != test.wantSSL || got.includeData != test.wantData {
				t.Fatalf("parsed command = %#v", got)
			}
		})
	}
}

func TestMaintenanceRestoreConfirmationIsExact(t *testing.T) {
	for _, test := range []struct {
		value string
		valid bool
	}{
		{value: "RESTORE\n", valid: true},
		{value: "RESTORE\r\n", valid: true},
		{value: " restore\n"},
		{value: "RESTORE \n"},
		{value: "restore\n"},
	} {
		if got := validMaintenanceRestoreConfirmation(test.value); got != test.valid {
			t.Errorf("validMaintenanceRestoreConfirmation(%q) = %t; want %t", test.value, got, test.valid)
		}
	}
}

func TestApplyPreparedBackupRollsBackEarlierTargetsAfterLaterFailure(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	cacheDir := filepath.Join(root, "cache")
	stage := filepath.Join(root, "stage")
	if err := os.MkdirAll(filepath.Join(configDir, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "server.yml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cacheDir, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stage, "server.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldDropIn := filepath.Join(configDir, "server.d", "settings.yml")
	if err := os.WriteFile(oldDropIn, []byte("old: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml", "keep"), []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "server.d", "settings.yml"), []byte("new: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "server.yml"), []byte("new: config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Config: configDir, Cache: cacheDir}}
	if err := applyPreparedBackup(settings, stage); err == nil {
		t.Fatal("applyPreparedBackup() succeeded despite a later target failure")
	}
	content, err := os.ReadFile(oldDropIn)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "old: true\n" {
		t.Fatalf("earlier target was not rolled back: %q", content)
	}
	content, err = os.ReadFile(filepath.Join(configDir, "server.yml", "keep"))
	if err != nil || string(content) != "preserve" {
		t.Fatalf("later target was not preserved: content=%q err=%v", content, err)
	}
}

func TestRestoreTransactionPreservesRecoverySnapshotWhenRollbackFails(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	cacheDir := filepath.Join(root, "cache")
	stage := filepath.Join(root, "stage")
	for _, directory := range []string{configDir, filepath.Join(cacheDir, "tmp"), stage} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	targetPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(targetPath, []byte("before: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "server.yml"), []byte("after: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transaction, err := beginPreparedRestore(serverSettings{directories: config.Directories{Config: configDir, Cache: cacheDir}}, stage)
	if err != nil {
		t.Fatal(err)
	}
	transaction.targets[0].backup = filepath.Join(transaction.rollbackRoot, "missing-snapshot")
	rollbackErr := transaction.rollback()
	if rollbackErr == nil || !strings.Contains(rollbackErr.Error(), transaction.rollbackRoot) {
		t.Fatalf("rollback error = %v; want recovery path %q", rollbackErr, transaction.rollbackRoot)
	}
	rollbackRoot := transaction.rollbackRoot
	if err := transaction.close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(rollbackRoot); err != nil || !info.IsDir() {
		t.Fatalf("recovery snapshot was not preserved: info=%v error=%v", info, err)
	}
}

func TestRollbackPreparedRestoreClosesDatabaseBeforeRestoringDatabaseFile(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	cacheDir := filepath.Join(root, "cache")
	stage := filepath.Join(root, "stage")
	databasePath := filepath.Join(root, "server.db")
	for _, directory := range []string{configDir, filepath.Join(cacheDir, "tmp"), stage} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, "server.db"), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{
		directories:    config.Directories{Config: configDir, Cache: cacheDir},
		databaseDriver: "sqlite",
		databaseURL:    databasePath,
	}
	transaction, err := beginPreparedRestore(settings, stage)
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := rollbackPreparedRestore(store, transaction); err != nil {
		t.Fatal(err)
	}
	if err := transaction.close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatalf("open database after rollback: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if _, err := reopened.ListAppSecrets(context.Background()); err != nil {
		t.Fatalf("read restored database after rollback: %v", err)
	}
}

func TestApplyPreparedBackupReplacesSelectedDirectories(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	cacheDir := filepath.Join(root, "cache")
	stage := filepath.Join(root, "stage")
	oldPath := filepath.Join(configDir, "server.d", "removed.yml")
	newPath := filepath.Join(stage, "server.d", "current.yml")
	for _, directory := range []string{filepath.Dir(oldPath), filepath.Dir(newPath), filepath.Join(cacheDir, "tmp")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(oldPath, []byte("old: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Config: configDir, Cache: cacheDir}}
	if err := applyPreparedBackup(settings, stage); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("stale file remained after restore: %v", err)
	}
	content, err := os.ReadFile(newPath)
	if err != nil || string(content) != "new: true\n" {
		t.Fatalf("restored file = %q, error = %v", content, err)
	}
}

func TestInterruptedRestoreRecoversBeforeStartupContinues(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	cacheDir := filepath.Join(root, "cache")
	stage := filepath.Join(root, "archive")
	target := filepath.Join(configDir, "server.yml")
	for _, directory := range []string{configDir, filepath.Join(cacheDir, "tmp"), stage} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(target, []byte("before: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "server.yml"), []byte("after: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Config: configDir, Cache: cacheDir}}
	transaction, err := beginPreparedRestore(settings, stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := transaction.apply(settings, stage); err != nil {
		t.Fatal(err)
	}
	if err := recoverInterruptedRestores(cacheDir); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "before: true\n" {
		t.Fatalf("interrupted restore target = %q, %v; want original content", content, err)
	}
}

func TestCommittedRestoreSurvivesStartupRecovery(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	cacheDir := filepath.Join(root, "cache")
	stage := filepath.Join(root, "archive")
	target := filepath.Join(configDir, "server.yml")
	for _, directory := range []string{configDir, filepath.Join(cacheDir, "tmp"), stage} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(target, []byte("before: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "server.yml"), []byte("after: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Config: configDir, Cache: cacheDir}}
	transaction, err := beginPreparedRestore(settings, stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := transaction.apply(settings, stage); err != nil {
		t.Fatal(err)
	}
	if err := transaction.commit(); err != nil {
		t.Fatal(err)
	}
	if err := recoverInterruptedRestores(cacheDir); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "after: true\n" {
		t.Fatalf("committed restore target = %q, %v; want restored content", content, err)
	}
}

func TestPGPKeyMaterialMismatchIncludesMissingOrRevokedKey(t *testing.T) {
	tests := []struct {
		name                 string
		archived, live       string
		archivedHas, liveHas bool
		want                 bool
	}{
		{name: "same key", archived: "AABB", live: "aabb", archivedHas: true, liveHas: true},
		{name: "different key", archived: "AABB", live: "CCDD", archivedHas: true, liveHas: true, want: true},
		{name: "archive key absent", live: "AABB", liveHas: true, want: true},
		{name: "live key absent", archived: "AABB", archivedHas: true, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := pgpKeyMaterialMismatch(test.archived, test.archivedHas, test.live, test.liveHas); got != test.want {
				t.Fatalf("pgpKeyMaterialMismatch() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestServiceStatusStateRecognizesFailedSystemdServiceAsInactive(t *testing.T) {
	active, inactive := serviceStatusState(service.Systemd, "loaded: loaded (foo); disabled; preset: disabled\nactive: failed (result: exit-code)")
	if active || !inactive {
		t.Fatalf("serviceStatusState() = active %t, inactive %t; want inactive", active, inactive)
	}
}

func TestServiceStatusStateDetectsEverySupportedManager(t *testing.T) {
	tests := []struct {
		name     string
		kind     service.ManagerKind
		active   string
		inactive string
	}{
		{name: "systemd", kind: service.Systemd, active: "active (running)", inactive: "inactive"},
		{name: "user systemd", kind: service.UserSystemd, active: "active (exited)", inactive: "failed"},
		{name: "openrc", kind: service.OpenRC, active: "started", inactive: "stopped"},
		{name: "runit", kind: service.Runit, active: "run: casai", inactive: "down: casai"},
		{name: "s6", kind: service.S6, active: "up 123", inactive: "down 123"},
		{name: "launchd", kind: service.Launchd, active: "pid = 123", inactive: "could not find service"},
		{name: "launch agent", kind: service.LaunchAgent, active: "state = running", inactive: "not found"},
		{name: "windows service", kind: service.WindowsService, active: "running", inactive: "stopped"},
		{name: "task scheduler", kind: service.TaskScheduler, active: "running", inactive: "ready"},
		{name: "bsd rc", kind: service.BSDRCD, active: "casai is running", inactive: "casai is not running"},
		{name: "sysv init", kind: service.SysVinit, active: "casai is running", inactive: "casai is stopped"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			active, inactive := serviceStatusState(test.kind, test.active)
			if !active || inactive {
				t.Errorf("active status = (%t, %t)", active, inactive)
			}
			active, inactive = serviceStatusState(test.kind, test.inactive)
			if active || !inactive {
				t.Errorf("inactive status = (%t, %t)", active, inactive)
			}
		})
	}
	if active, inactive := serviceStatusState(service.ManagerKind("unknown"), "unknown"); active || inactive {
		t.Fatalf("unknown service status = (%t, %t)", active, inactive)
	}
}

func TestRenderMaintenanceBackupNoticeUsesConfiguredTemplate(t *testing.T) {
	configDir := t.TempDir()
	templateDir := filepath.Join(configDir, "template", "email")
	if err := os.MkdirAll(templateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templateDir, "backup_failed"), []byte("Subject: {app_name} failed: {filename}\n---\n{error}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{
		directories: config.Directories{Config: configDir},
		values: map[string]any{
			"branding": map[string]any{"title": "Configured Casai"},
			"notify":   map[string]any{"email": map[string]any{"events": []any{"backup_failed"}}},
		},
	}
	t.Setenv("DOMAIN", "backup.example.com")
	setURLResolver(settings)
	subject, body, enabled, err := renderMaintenanceBackupNotice(settings, "backup.failed", "filename=nightly.tar.gz permission denied")
	if err != nil || !enabled {
		t.Fatalf("renderMaintenanceBackupNotice() enabled=%t err=%v", enabled, err)
	}
	if subject != "Configured Casai failed: nightly.tar.gz" || !strings.Contains(body, "permission denied") {
		t.Fatalf("rendered notice = (%q, %q)", subject, body)
	}
}

func TestMaintenanceBackupNoticeSkipsUnavailableSMTP(t *testing.T) {
	settings := serverSettings{values: map[string]any{
		"contact": map[string]any{"admin": map[string]any{"email": "operator@example.test"}},
		"notify":  map[string]any{"email": map[string]any{"events": []any{"backup_complete"}}},
	}}
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values })
	if err := sendMaintenanceBackupNotice(context.Background(), settings, notifier, "backup_complete", "filename=manual.tar.gz size=1"); err != nil {
		t.Fatalf("unavailable SMTP changed backup result: %v", err)
	}
}

func TestMaintenanceBackupArchiveHelpers(t *testing.T) {
	t.Setenv("CASAI_BACKUP_PASSWORD", "archive-password")
	password, err := maintenanceArchivePassword("backup.tar.gz.enc")
	if err != nil || string(password) != "archive-password" {
		t.Fatalf("encrypted archive password = %q, error = %v", password, err)
	}
	password, err = maintenanceArchivePassword("backup.tar.gz")
	if err != nil || password != nil {
		t.Fatalf("plain archive password = %q, error = %v", password, err)
	}
	t.Setenv("CASAI_BACKUP_PASSWORD_NEW", "next-password")
	password, err = maintenanceNewBackupPassword()
	if err != nil || string(password) != "next-password" {
		t.Fatalf("new backup password = %q, error = %v", password, err)
	}
	if !manifestContains([]string{"server.db", "security/pgp.pub.asc"}, "server.db") || manifestContains([]string{"server.db"}, "missing") {
		t.Fatal("backup manifest membership check returned an incorrect result")
	}
}

func TestBackupVersionMismatchWarningDoesNotBlockRestore(t *testing.T) {
	if got, want := backupVersionMismatchWarning("1.0.0", "2.0.0"), "warning: backup version 1.0.0 differs from running version 2.0.0"; got != want {
		t.Fatalf("version mismatch warning = %q, want %q", got, want)
	}
	for _, version := range []string{"", "2.0.0"} {
		if got := backupVersionMismatchWarning(version, "2.0.0"); got != "" {
			t.Errorf("version %q produced unexpected warning %q", version, got)
		}
	}
}

func TestRemoteRestoreActionsKeepSecretAndDatabaseDecisionsIndependent(t *testing.T) {
	tests := []struct {
		name                  string
		driver                string
		contents              []string
		remoteData            bool
		remoteSecrets         bool
		keyMaterialMismatch   bool
		wantSeed, wantSecrets bool
	}{
		{name: "sqlite seeds empty remote", driver: "sqlite", contents: []string{"server.db", "app_secrets.json"}, wantSeed: true, wantSecrets: true},
		{name: "sqlite does not seed populated remote", driver: "sqlite", contents: []string{"server.db", "app_secrets.json"}, remoteData: true, wantSecrets: true},
		{name: "remote source does not seed", driver: "libsql", contents: []string{"server.db", "app_secrets.json"}, wantSecrets: true},
		{name: "legacy sqlite manifest uses contents", contents: []string{"server.db", "app_secrets.json"}, wantSeed: true, wantSecrets: true},
		{name: "legacy without database is not sqlite", contents: []string{"server.yml"}},
		{name: "archive secrets fill empty remote despite app data", driver: "sqlite", contents: []string{"server.db", "app_secrets.json"}, remoteData: true, wantSecrets: true},
		{name: "live secrets stay authoritative", driver: "sqlite", contents: []string{"server.db", "app_secrets.json"}, remoteSecrets: true, wantSeed: true},
		{name: "key mismatch keeps archived secrets", driver: "sqlite", contents: []string{"server.db", "app_secrets.json"}, keyMaterialMismatch: true, wantSeed: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			seed, restoreSecrets := remoteRestoreActions(test.driver, test.contents, test.remoteData, test.remoteSecrets, test.keyMaterialMismatch)
			if seed != test.wantSeed || restoreSecrets != test.wantSecrets {
				t.Fatalf("remoteRestoreActions() = (%t, %t), want (%t, %t)", seed, restoreSecrets, test.wantSeed, test.wantSecrets)
			}
		})
	}
}

func TestRestoreFileHelpersKeepPrivateModesAndSkipLinks(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	destination := filepath.Join(root, "destination")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	privateSource := filepath.Join(source, "api-token.txt")
	publicSource := filepath.Join(source, "readme.txt")
	if err := os.WriteFile(privateSource, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publicSource, []byte("public"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(privateSource, filepath.Join(source, "escaped-key")); err != nil {
		t.Fatal(err)
	}
	if err := copyMaintenanceTree(source, destination); err != nil {
		t.Fatal(err)
	}
	for name, wantMode := range map[string]os.FileMode{"api-token.txt": 0o600, "readme.txt": 0o644} {
		info, err := os.Stat(filepath.Join(destination, name))
		if err != nil || info.Mode().Perm() != wantMode {
			t.Errorf("restored %s mode = %v, error = %v; want %04o", name, info, err, wantMode)
		}
	}
	if _, err := os.Lstat(filepath.Join(destination, "escaped-key")); !os.IsNotExist(err) {
		t.Fatalf("restore copied a symbolic link: %v", err)
	}
	for _, name := range []string{"key.pem", "private.key", "token.json", "secret.txt", "credentials.yml", "readme.txt"} {
		if got := privateRestoreFile(name); got != (name != "readme.txt") {
			t.Errorf("privateRestoreFile(%q) = %t", name, got)
		}
	}
}

func TestRestoreReferencedTLSCopiesOnlyConfiguredRegularFiles(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "cache-key"), []byte("private-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "cache-ca"), []byte("public-cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{
		directories: config.Directories{Config: configDir},
		values:      map[string]any{"db": map[string]any{"cache": map[string]any{"tls": map[string]any{"key": "tls/cache.key", "ca": "tls/ca.pem"}}}},
	}
	if err := restoreReferencedTLS(settings, stage); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path string
		mode os.FileMode
		want string
	}{
		{path: filepath.Join(configDir, "tls", "cache.key"), mode: 0o600, want: "private-key"},
		{path: filepath.Join(configDir, "tls", "ca.pem"), mode: 0o644, want: "public-cert"},
	} {
		content, err := os.ReadFile(test.path)
		info, statErr := os.Stat(test.path)
		if err != nil || statErr != nil || string(content) != test.want || info.Mode().Perm() != test.mode {
			t.Errorf("restored TLS file %s = %q, info=%v, errors=(%v,%v)", test.path, content, info, err, statErr)
		}
	}
}

func TestRestoreExternalTLSRewritesConfiguredPaths(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"cert.pem": "certificate", "key.pem": "private-key"} {
		if err := os.WriteFile(filepath.Join(stage, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	settings := serverSettings{
		directories: config.Directories{Config: configDir},
		sources: map[string]config.ConfigSource{
			"ssl.cert": {Kind: "default"},
			"ssl.key":  {Kind: "default"},
		},
	}
	if err := restoreExternalTLS(settings, stage); err != nil {
		t.Fatal(err)
	}
	certificatePath := filepath.Join(configDir, "ssl", "casai-restore-cert.pem")
	keyPath := filepath.Join(configDir, "ssl", "casai-restore-key.pem")
	for path, wantMode := range map[string]os.FileMode{certificatePath: 0o644, keyPath: 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != wantMode {
			t.Errorf("restored external TLS file %s mode = %v, error = %v; want %04o", path, info, err, wantMode)
		}
	}
	serverConfig, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil || !strings.Contains(string(serverConfig), certificatePath) || !strings.Contains(string(serverConfig), keyPath) {
		t.Fatalf("restored TLS paths were not written to config: %q, error = %v", serverConfig, err)
	}
}

func TestPreparedBackupTargetsCoverSelectedRestoreContent(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	for _, directory := range []string{"server.d", "security", "template", "ssl", "assets", "data", "tls", "ssl-external", "unlisted"} {
		if err := os.MkdirAll(filepath.Join(stage, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"server.db", "server.yml", "secrets.yml", "other.txt"} {
		if err := os.WriteFile(filepath.Join(stage, name), []byte("selected"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, "tls", "cache-key"), []byte("tls"), 0o600); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	settings := serverSettings{
		directories:    config.Directories{Config: configDir, Data: dataDir},
		databaseDriver: "sqlite", databaseDir: dataDir,
		values:  map[string]any{"db": map[string]any{"cache": map[string]any{"tls": map[string]any{"key": "ssl/cache.key"}}}},
		sources: map[string]config.ConfigSource{"ssl.cert": {Kind: "file", Name: filepath.Join(root, "operator.yml")}},
	}
	targets, err := preparedBackupTargets(settings, stage)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		filepath.Join(configDir, "server.d"):         true,
		filepath.Join(configDir, "security"):         true,
		filepath.Join(configDir, "template"):         true,
		filepath.Join(configDir, "ssl"):              true,
		dataDir:                                      true,
		filepath.Join(configDir, "ssl", "cache.key"): true,
		filepath.Join(configDir, "server.yml"):       true,
		filepath.Join(root, "operator.yml"):          true,
		filepath.Join(configDir, "secrets.yml"):      true,
		filepath.Join(dataDir, "server.db"):          true,
	}
	for _, target := range targets {
		if !want[target.path] {
			t.Errorf("unexpected restore target %s", target.path)
		}
		delete(want, target.path)
	}
	for path := range want {
		t.Errorf("missing restore target %s", path)
	}
	assetsStage := filepath.Join(root, "assets-stage")
	if err := os.MkdirAll(filepath.Join(assetsStage, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	assetTargets, err := preparedBackupTargets(settings, assetsStage)
	if err != nil {
		t.Fatal(err)
	}
	if len(assetTargets) != 1 || assetTargets[0].path != filepath.Join(dataDir, "assets") {
		t.Fatalf("assets-only restore targets = %#v", assetTargets)
	}
	settings.databaseDriver = "postgres"
	remoteTargets, err := preparedBackupTargets(settings, stage)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range remoteTargets {
		if target.path == filepath.Join(dataDir, "server.db") {
			t.Fatal("remote restore included the local SQLite database")
		}
	}
}

func TestMaintenanceBackupPathAndKeyHelpers(t *testing.T) {
	databaseDir := filepath.Join(t.TempDir(), "data")
	for _, test := range []struct {
		name string
		url  string
		want string
	}{
		{name: "default path", want: filepath.Join(databaseDir, "server.db")},
		{name: "remote database", url: "postgres://db.example.test/casai", want: filepath.Join(databaseDir, "server.db")},
		{name: "sqlite file URL", url: "file:/var/lib/casai/server.db?mode=rwc", want: "/var/lib/casai/server.db"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := sqliteRestorePath(serverSettings{databaseDir: databaseDir, databaseURL: test.url}); got != test.want {
				t.Fatalf("sqliteRestorePath() = %q, want %q", got, test.want)
			}
		})
	}
	stage := t.TempDir()
	securityDir := filepath.Join(stage, "security")
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(stage, "secrets.yml"), filepath.Join(securityDir, "pgp.pub.asc"), filepath.Join(securityDir, "pgp.priv.asc.enc")} {
		if err := os.WriteFile(path, []byte("backup secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeArchivedKeyMaterial(stage); err != nil {
		t.Fatal(err)
	}
	if err := removeArchivedKeyMaterial(stage); err != nil {
		t.Fatalf("removing already absent archived key material: %v", err)
	}
	for _, path := range []string{filepath.Join(stage, "secrets.yml"), filepath.Join(securityDir, "pgp.pub.asc"), filepath.Join(securityDir, "pgp.priv.asc.enc")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("archived key material remains at %s: %v", path, err)
		}
	}
	if _, available, err := pgpFingerprint(securityDir); err != nil || available {
		t.Fatalf("empty PGP key directory available=%t error=%v", available, err)
	}
	publicKeyPath := filepath.Join(securityDir, "pgp.pub.asc")
	if err := os.Symlink(filepath.Join(stage, "secrets.yml"), publicKeyPath); err != nil {
		t.Fatal(err)
	}
	if _, available, err := pgpFingerprint(securityDir); err == nil || available {
		t.Fatalf("symbolic-link PGP public key available=%t error=%v", available, err)
	}
}

func TestBackupPasswordsFailClosedWithoutInteractiveInput(t *testing.T) {
	t.Setenv("CASAI_BACKUP_PASSWORD", "")
	t.Setenv("CASAI_BACKUP_PASSWORD_NEW", "")
	if _, err := maintenanceArchivePassword("backup.tar.gz.enc"); err == nil || !strings.Contains(err.Error(), "CASAI_BACKUP_PASSWORD") {
		t.Fatalf("encrypted archive password error = %v; want non-interactive environment guidance", err)
	}
	if _, err := maintenanceNewBackupPassword(); err == nil || !strings.Contains(err.Error(), "CASAI_BACKUP_PASSWORD_NEW") {
		t.Fatalf("new scheduled password error = %v; want non-interactive environment guidance", err)
	}
}
