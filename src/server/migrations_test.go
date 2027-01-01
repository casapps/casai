package server

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/database"
)

func TestRunMigrationsFixture(t *testing.T) {
	if err := runMigrations(context.Background(), nil, "", migrationSteps); err != nil {
		t.Fatalf("empty migration list: %v", err)
	}

	runDir := migrationTestRunDir(t)
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(runDir, "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()

	var applied []string
	steps := []migrationStep{
		{version: "202612311400", apply: func(context.Context, *database.Store) error {
			applied = append(applied, "old")
			return nil
		}},
		{version: "202612311500", apply: func(ctx context.Context, store *database.Store) error {
			applied = append(applied, "fixture")
			return store.SetServerState(ctx, "migration_fixture", "applied")
		}},
	}
	if err := runMigrations(context.Background(), store, "202612311450", steps); err != nil {
		t.Fatalf("run fixture migration: %v", err)
	}
	if !reflect.DeepEqual(applied, []string{"fixture"}) {
		t.Fatalf("applied migrations = %v, want [fixture]", applied)
	}
	value, found, err := store.GetServerState(context.Background(), "migration_fixture")
	if err != nil || !found || value != "applied" {
		t.Fatalf("fixture state = %q, found %v, err %v", value, found, err)
	}
	version, found, err := store.GetServerState(context.Background(), "spec_version")
	if err != nil || !found || version != "202612311500" {
		t.Fatalf("recorded migration version = %q, found %v, err %v", version, found, err)
	}
}

func migrationTestRunDir(t *testing.T) string {
	t.Helper()
	projectRoot := filepath.Join("..", "..")
	contents, err := os.ReadFile(filepath.Join(projectRoot, "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	projectOrg := ideaValue(contents, "project_org")
	internalName := ideaValue(contents, "internal_name")
	if projectOrg == "" || internalName == "" {
		t.Fatal("IDEA.md must define project_org and internal_name")
	}
	root := os.Getenv("PROJECT_TMP_DIR")
	if root == "" {
		root = os.Getenv("TMPDIR")
	}
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(home, ".local", "tmp")
	}
	base := filepath.Join(root, projectOrg, internalName, "runs")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	runDir, err := os.MkdirTemp(base, internalName+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(runDir); err != nil {
			t.Errorf("remove migration fixture directory: %v", err)
		}
	})
	return runDir
}

func ideaValue(contents []byte, key string) string {
	prefix := key + ":"
	for _, line := range strings.Split(string(contents), "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}
