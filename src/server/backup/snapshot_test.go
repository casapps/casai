package backup

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
)

func TestSnapshotSourcesStagesSelectedServerFilesAndRedactsSecrets(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	for _, directory := range []string{configDir, dataDir, cacheDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  mode: production\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: operator-secret\nbackup:\n  encryption:\n    password: backup-secret\nsecurity:\n  encryption_key: retained-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "unselected.marker"), []byte("must not enter"), 0o600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dataDir, "server.db")
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: databasePath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.InitializeAppSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	files, cleanup, err := SnapshotSources(context.Background(), SnapshotOptions{
		ConfigDir: configDir, DataDir: dataDir, CacheDir: cacheDir,
		DatabasePath: databasePath, SourceDriver: "sqlite", Store: store,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup(files)
	byName := make(map[string]string, len(files))
	for _, file := range files {
		byName[file.Name] = file.Path
	}
	for _, required := range []string{"server.yml", "secrets.yml", "server.db", "app_secrets.json"} {
		if byName[required] == "" {
			t.Errorf("snapshot is missing %q", required)
		}
	}
	if _, exists := byName["unselected.marker"]; exists {
		t.Fatal("snapshot included an unselected configuration file")
	}
	secrets, err := os.ReadFile(byName["secrets.yml"])
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"operator-secret", "backup-secret"} {
		if strings.Contains(string(secrets), forbidden) {
			t.Errorf("snapshot secrets contain %q", forbidden)
		}
	}
	if !strings.Contains(string(secrets), "retained-key") {
		t.Fatal("snapshot removed a non-password secret")
	}
	var exported []database.SecretRecord
	content, err := os.ReadFile(byName["app_secrets.json"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &exported); err != nil || len(exported) == 0 {
		t.Fatalf("exported app secrets = %d records, error = %v", len(exported), err)
	}
}

func TestCleanStaleSnapshotsRemovesOnlyOldOwnedStages(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	stageRoot := filepath.Join(root, "tmp")
	stale := filepath.Join(stageRoot, "casai-backup-snapshot-stale")
	staleRestore := filepath.Join(stageRoot, "casai-restore-stale")
	active := filepath.Join(stageRoot, "casai-backup-snapshot-active")
	unrelated := filepath.Join(stageRoot, "other-temp")
	for _, path := range []string{stale, staleRestore, active, unrelated} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleRestore, old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := CleanStaleSnapshots(root)
	if err != nil || len(removed) != 2 {
		t.Fatalf("removed snapshots = %v, error = %v", removed, err)
	}
	removedSet := map[string]bool{removed[0]: true, removed[1]: true}
	if !removedSet[stale] || !removedSet[staleRestore] {
		t.Fatalf("removed snapshots = %v, want stale snapshot and restore stages", removed)
	}
	for _, path := range []string{active, unrelated} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("unrelated or active staging directory %s was removed: %v", path, err)
		}
	}
}
