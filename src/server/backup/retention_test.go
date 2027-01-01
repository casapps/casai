package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRetentionKeepsIncrementalBaseBeyondCount(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("same"), 0600); err != nil {
		t.Fatal(err)
	}
	baseName := "casai_backup_2026-01-01.tar.gz"
	if _, err := CreateFull(directory, baseName, "1.0", "sqlite", time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC), []FileSource{{Path: source, Name: "server.yml"}}, nil); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(root, baseName))
	if err != nil {
		t.Fatal(err)
	}
	newestName := "casai_backup_2026-01-02.tar.gz"
	if _, err := CreateFull(directory, newestName, "1.0", "sqlite", time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC), []FileSource{{Path: source, Name: "server.yml"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateIncremental(directory, "casai-daily.tar.gz", "1.0", "sqlite", time.Now(), baseName, base, []FileSource{{Path: source, Name: "server.yml"}}, nil); err != nil {
		t.Fatal(err)
	}
	deleted, err := ApplyRetention(directory, "casai", RetentionPolicy{MaxBackups: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 0 {
		t.Fatalf("retention deleted %v despite incremental base protection", deleted)
	}
	for _, name := range []string{baseName, newestName, "casai-daily.tar.gz"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("protected or retained backup %s missing: %v", name, err)
		}
	}
}

func TestParseMaxTotalSize(t *testing.T) {
	for _, test := range []struct {
		value  string
		volume int64
		want   int64
	}{
		{value: "10%", volume: 1000, want: 100},
		{value: "50G", want: 50 << 30},
		{value: "2048", want: 2048},
		{value: "off", want: 0},
	} {
		got, err := ParseMaxTotalSize(test.value, test.volume)
		if err != nil || got != test.want {
			t.Errorf("ParseMaxTotalSize(%q) = %d, %v; want %d, nil", test.value, got, err, test.want)
		}
	}
	for _, value := range []string{"101%", "10%", "1XB", "-1"} {
		volume := int64(100)
		if value == "10%" {
			volume = 0
		}
		if _, err := ParseMaxTotalSize(value, volume); err == nil {
			t.Errorf("ParseMaxTotalSize(%q) succeeded", value)
		}
	}
}

func TestBackupNameDateIncludesTimestampedCollisionSuffix(t *testing.T) {
	want := time.Date(2026, time.December, 27, 1, 2, 3, 0, time.UTC)
	for _, name := range []string{
		"casai_backup_2026-12-27_010203.tar.gz",
		"casai_backup_2026-12-27_010203_01.tar.gz.enc",
	} {
		if got := backupNameDate(name, "casai_backup_"); !got.Equal(want) {
			t.Errorf("backupNameDate(%q) = %s, want %s", name, got, want)
		}
	}
}
