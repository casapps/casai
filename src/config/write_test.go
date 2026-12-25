package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteConfigValuePreservesOtherSettingsAndComments(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "server.yml")
	contents := "# File header\nserver:\n  # Port explanation\n  port: 64000\nweb:\n  cors: '*'\n"
	if err := os.WriteFile(filePath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigValue(filePath, "server.port", 64580, ""); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"# File header", "# Port explanation", "port: 64580", "cors: '*'"} {
		if !strings.Contains(string(updated), expected) {
			t.Errorf("updated configuration is missing %q:\n%s", expected, updated)
		}
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("configuration file mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWriteConfigValueCreatesNestedSetting(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "server.yml")
	header := "# Base configuration. Drop-ins override it."
	if err := WriteConfigValue(filePath, "server.address", "[::]", header); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "# Base configuration. Drop-ins override it.\nserver:\n  address: '[::]'\n" {
		t.Fatalf("created configuration = %q", contents)
	}
}

func TestWriteConfigValueRejectsNonMappingParentWithoutChangingFile(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "server.yml")
	contents := []byte("server: production\n")
	if err := os.WriteFile(filePath, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigValue(filePath, "server.port", 64580, ""); err == nil {
		t.Fatal("WriteConfigValue accepted a scalar parent")
	}
	got, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(contents) {
		t.Fatalf("failed update changed file to %q", got)
	}
}
