package backup

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCreateAndVerifyFullArchive(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("server:\n  port: 8080\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC)
	manifest, err := CreateFull(directory, "casai_backup_2026-01-02.tar.gz", "1.2.3", "sqlite", snapshot, []FileSource{{Path: source, Name: "server.yml"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(filepath.Join(root, "casai_backup_2026-01-02.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyArchive(bytes.NewReader(archive), nil, VerifyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if verified.SHA256 != manifest.SHA256 || verified.SourceDriver != "sqlite" {
		t.Fatalf("verified manifest = %#v, want checksum %q and sqlite", verified, manifest.SHA256)
	}
}

func TestEncryptedArchiveAuthenticatesPasswordAndContents(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "data.json")
	if err := os.WriteFile(source, []byte(`{"key":"value"}`), 0600); err != nil {
		t.Fatal(err)
	}
	password := []byte("not-written-to-archive")
	_, err = CreateFull(directory, "casai_backup_2026-01-02.tar.gz.enc", "1.2.3", "sqlite", time.Now(), []FileSource{{Path: source, Name: "data.json"}}, password)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(filepath.Join(root, "casai_backup_2026-01-02.tar.gz.enc"))
	if err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyArchive(bytes.NewReader(archive), password, VerifyLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if !verified.Encrypted || verified.Encryption != "AES-256-GCM" {
		t.Fatalf("verified encryption metadata = %#v", verified)
	}
	if _, err := VerifyArchive(bytes.NewReader(archive), []byte("wrong"), VerifyLimits{}); err == nil {
		t.Fatal("VerifyArchive() accepted the wrong password")
	}
}

func TestPasswordMatchesUsesValidatedEncryptedHeader(t *testing.T) {
	archive, err := encryptArchive([]byte("payload"), []byte("correct horse"))
	if err != nil {
		t.Fatal(err)
	}
	matches, err := PasswordMatches(archive, []byte("correct horse"))
	if err != nil || !matches {
		t.Fatalf("matching password = %v, %v", matches, err)
	}
	matches, err = PasswordMatches(archive, []byte("different"))
	if err != nil || matches {
		t.Fatalf("different password = %v, %v", matches, err)
	}
	corrupt := append([]byte(nil), archive...)
	corrupt[21] = 0
	corrupt[22] = 0
	corrupt[23] = 0
	corrupt[24] = 1
	if _, err := PasswordMatches(corrupt, []byte("correct horse")); err == nil {
		t.Fatal("invalid header parameters were accepted")
	}
}

func TestArchivePathTraversalRejected(t *testing.T) {
	for _, name := range []string{"../outside", "a/../outside", "/absolute", `a\\b`} {
		if _, err := cleanArchivePath(name); err == nil {
			t.Errorf("cleanArchivePath(%q) succeeded", name)
		}
	}
	if IsArchivePathWithin(t.TempDir(), "../outside") {
		t.Fatal("IsArchivePathWithin() accepted traversal")
	}
}

func TestIncrementalArchiveRestoresCumulativeSnapshot(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(root, "current.json")
	removed := filepath.Join(root, "removed.txt")
	if err := os.WriteFile(current, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(removed, []byte("remove me"), 0600); err != nil {
		t.Fatal(err)
	}
	baseName := "casai_backup_2026-01-02.tar.gz"
	_, err = CreateFull(directory, baseName, "1.2.3", "sqlite", time.Now(), []FileSource{{Path: current, Name: "current.json"}, {Path: removed, Name: "removed.txt"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseArchive, err := os.ReadFile(filepath.Join(root, baseName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(current, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	incrementalName := "casai-daily.tar.gz"
	incremental, err := CreateIncremental(directory, incrementalName, "1.2.3", "sqlite", time.Now(), baseName, baseArchive, []FileSource{{Path: current, Name: "current.json"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if incremental.Type != "incremental" || len(incremental.Deleted) != 1 || incremental.Deleted[0] != "removed.txt" {
		t.Fatalf("incremental manifest = %#v", incremental)
	}
	incrementalArchive, err := os.ReadFile(filepath.Join(root, incrementalName))
	if err != nil {
		t.Fatal(err)
	}
	restore := filepath.Join(root, "restore")
	if err := os.Mkdir(restore, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreIncremental(bytes.NewReader(baseArchive), bytes.NewReader(incrementalArchive), baseName, nil, restore, VerifyLimits{}); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(restore, "current.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "new" {
		t.Fatalf("restored file = %q, want new", contents)
	}
	if _, err := os.Stat(filepath.Join(restore, "removed.txt")); !os.IsNotExist(err) {
		t.Fatalf("deleted file remains after incremental restore: %v", err)
	}
}

func TestDailyRunKeepsBaseAndPublishesVerifiedRollingIncremental(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 27, 2, 0, 0, 0, time.UTC)
	options := DailyOptions{
		Project: "casai", AppVersion: "1.2.3", SourceDriver: "sqlite", Now: func() time.Time { return now },
		Retention: RetentionPolicy{MaxBackups: 1},
		Snapshot:  func(time.Time) ([]FileSource, error) { return []FileSource{{Path: source, Name: "server.yml"}}, nil },
	}
	first, err := RunDaily(directory, options)
	if err != nil {
		t.Fatal(err)
	}
	if first.Incremental != nil {
		t.Fatal("first daily run created an incremental without a base")
	}
	if err := os.WriteFile(source, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := RunDaily(directory, options)
	if err != nil {
		t.Fatal(err)
	}
	if second.Incremental == nil || second.Incremental.BaseBackup != first.FullFilename {
		t.Fatalf("second daily result = %#v", second)
	}
	if _, err := os.Stat(filepath.Join(root, "casai-daily.tar.gz")); err != nil {
		t.Fatalf("daily incremental missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, second.Incremental.BaseBackup)); err != nil {
		t.Fatalf("incremental base was pruned: %v", err)
	}
}

func TestDailyPasswordChangeKeepsOldPairUntilNewBaseIncremental(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 27, 2, 0, 0, 0, time.UTC)
	options := DailyOptions{
		Project: "casai", AppVersion: "1.2.3", SourceDriver: "sqlite", Password: []byte("old-password"),
		Now: func() time.Time { return now },
		Snapshot: func(time.Time) ([]FileSource, error) {
			return []FileSource{{Path: source, Name: "server.yml"}}, nil
		},
	}
	first, err := RunDaily(directory, options)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if err := os.WriteFile(source, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := RunDaily(directory, options)
	if err != nil || second.Incremental == nil || second.Incremental.BaseBackup != first.FullFilename {
		t.Fatalf("old-password incremental = %#v, %v", second, err)
	}
	dailyPath := filepath.Join(root, "casai-daily.tar.gz.enc")
	oldDaily, err := os.ReadFile(dailyPath)
	if err != nil {
		t.Fatal(err)
	}
	options.Password = []byte("new-password")
	now = now.Add(24 * time.Hour)
	if err := os.WriteFile(source, []byte("third"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := RunDaily(directory, options)
	if err != nil || changed.Incremental != nil {
		t.Fatalf("password-change run = %#v, %v; want new full without incremental", changed, err)
	}
	retainedDaily, err := os.ReadFile(dailyPath)
	if err != nil || !bytes.Equal(retainedDaily, oldDaily) {
		t.Fatalf("old daily pair was replaced on password change: read error=%v", err)
	}
	now = now.Add(24 * time.Hour)
	if err := os.WriteFile(source, []byte("fourth"), 0o600); err != nil {
		t.Fatal(err)
	}
	rebased, err := RunDaily(directory, options)
	if err != nil || rebased.Incremental == nil || rebased.Incremental.BaseBackup != changed.FullFilename {
		t.Fatalf("new-password incremental = %#v, %v; want new full as base", rebased, err)
	}
}

func TestDailyCorruptEncryptedBaseSkipsIncrementalAndCreatesFull(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	warnings := make([]string, 0)
	now := time.Date(2026, time.December, 27, 2, 0, 0, 0, time.UTC)
	options := DailyOptions{
		Project: "casai", AppVersion: "1.2.3", SourceDriver: "sqlite", Password: []byte("backup-password"),
		Now:  func() time.Time { return now },
		Warn: func(value string) { warnings = append(warnings, value) },
		Snapshot: func(time.Time) ([]FileSource, error) {
			return []FileSource{{Path: source, Name: "server.yml"}}, nil
		},
	}
	first, err := RunDaily(directory, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, first.FullFilename), append([]byte(archiveMagic), []byte("broken header")...), 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	second, err := RunDaily(directory, options)
	if err != nil || second.Incremental != nil || second.FullFilename == first.FullFilename {
		t.Fatalf("corrupt-base run = %#v, %v; want a new full only", second, err)
	}
	if len(warnings) == 0 || warnings[len(warnings)-1] != "backup.previous_full_corrupt" {
		t.Fatalf("corrupt-base warnings = %#v", warnings)
	}
}

func TestDailySnapshotFailurePreservesExistingFullAndIncrementalPair(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 27, 2, 0, 0, 0, time.UTC)
	failSnapshot := false
	options := DailyOptions{
		Project: "casai", AppVersion: "1.2.3", SourceDriver: "sqlite",
		Now: func() time.Time { return now },
		Snapshot: func(time.Time) ([]FileSource, error) {
			if failSnapshot {
				return nil, errors.New("snapshot unavailable")
			}
			return []FileSource{{Path: source, Name: "server.yml"}}, nil
		},
	}
	first, err := RunDaily(directory, options)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if err := os.WriteFile(source, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := RunDaily(directory, options)
	if err != nil || second.Incremental == nil {
		t.Fatalf("initial incremental run = %#v, %v", second, err)
	}
	dailyPath := filepath.Join(root, "casai-daily.tar.gz")
	oldDaily, err := os.ReadFile(dailyPath)
	if err != nil {
		t.Fatal(err)
	}
	failSnapshot = true
	now = now.Add(24 * time.Hour)
	if _, err := RunDaily(directory, options); err == nil {
		t.Fatal("RunDaily succeeded after snapshot failure")
	}
	retainedDaily, err := os.ReadFile(dailyPath)
	if err != nil || !bytes.Equal(retainedDaily, oldDaily) {
		t.Fatalf("snapshot failure changed daily incremental: read error=%v", err)
	}
	if _, err := os.Stat(filepath.Join(root, first.FullFilename)); err != nil {
		t.Fatalf("snapshot failure removed the full base: %v", err)
	}
}

func TestTotalExpandedSizeRejectsOverflowAndLimitExcess(t *testing.T) {
	if total, err := totalExpandedSize(10, []FileEntry{{Size: 3}}, []FileEntry{{Size: 7}}); err != nil || total != 10 {
		t.Fatalf("exact-limit expanded size = (%d, %v), want 10", total, err)
	}
	for _, test := range []struct {
		limit int64
		files []FileEntry
	}{
		{limit: 10, files: []FileEntry{{Size: 11}}},
		{limit: math.MaxInt64, files: []FileEntry{{Size: -1}}},
		{limit: math.MaxInt64, files: []FileEntry{{Size: math.MaxInt64}, {Size: 1}}},
	} {
		if total, err := totalExpandedSize(test.limit, test.files); err == nil || total != 0 {
			t.Errorf("totalExpandedSize(%#v) = (%d, %v), want error", test.files, total, err)
		}
	}
}
