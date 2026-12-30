package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestValidNVDTimeAcceptsUTCWithoutZoneAndOffsets(t *testing.T) {
	for _, value := range []string{"1988-10-01T04:00:00.000", "2026-12-29T12:30:00Z", "2026-12-29T12:30:00+02:00"} {
		if !validNVDTime(value) {
			t.Errorf("validNVDTime(%q) = false", value)
		}
	}
	if validNVDTime("not-a-timestamp") {
		t.Fatal("validNVDTime accepted malformed timestamp")
	}
}

func TestStageReleaseVerifiesAndWritesVersionSelectorLast(t *testing.T) {
	binaryName := "casai-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	binary := []byte("verified release binary")
	digest := sha256.Sum256(binary)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/tags/v1.2.3":
			if _, err := fmt.Fprintf(w, `{"assets":[{"name":%q,"browser_download_url":%q},{"name":"sha256.txt","browser_download_url":%q}]}`, binaryName, server.URL+"/binary", server.URL+"/sha256"); err != nil {
				t.Errorf("write release response: %v", err)
			}
		case "/binary":
			_, _ = w.Write(binary)
		case "/sha256":
			if _, err := fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(digest[:]), binaryName); err != nil {
				t.Errorf("write digest response: %v", err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	directory := filepath.Join(t.TempDir(), "update")
	if err := StageRelease(context.Background(), server.Client(), server.URL+"/releases", "v1.2.3", directory); err != nil {
		t.Fatal(err)
	}
	gotBinary, err := os.ReadFile(filepath.Join(directory, "casai.new"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotBinary) != string(binary) {
		t.Fatal("staged binary does not match verified release")
	}
	version, err := os.ReadFile(filepath.Join(directory, "casai.new.version"))
	if err != nil {
		t.Fatal(err)
	}
	if string(version) != "v1.2.3\n" {
		t.Fatalf("version selector = %q", version)
	}
}

func TestMergeNVDModifiedRecordsReplaceMatchingIDs(t *testing.T) {
	old := json.RawMessage(`{"id":"CVE-1","published":"old"}`)
	other := json.RawMessage(`{"id":"CVE-2"}`)
	updated := json.RawMessage(`{"id":"CVE-1","published":"new"}`)
	got := mergeNVD([]json.RawMessage{old, other}, []json.RawMessage{updated})
	if len(got) != 2 || string(got[0]) != string(updated) || string(got[1]) != string(other) {
		t.Fatalf("mergeNVD() = %s, want updated CVE-1 and retained CVE-2", mustMarshal(got))
	}
}

func TestCheckReleaseChannelUsesNewestEligibleStableRelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.2.3","published_at":"2026-01-01T00:00:00Z"},{"tag_name":"v1.2.10","published_at":"2026-12-01T00:00:00Z"}]`))
	}))
	defer server.Close()
	latest, available, err := CheckReleaseChannel(context.Background(), server.Client(), server.URL, "stable", "v1.2.3", 0, time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if latest != "v1.2.10" || !available {
		t.Fatalf("CheckReleaseChannel() = (%q, %v), want (v1.2.10, true)", latest, available)
	}
}

func TestSelectBetaUsesStableOnPublicationTie(t *testing.T) {
	published := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	selected, ok := selectRelease([]release{
		{TagName: "v2.0.0", PublishedAt: published},
		{TagName: "v2.1.0-beta", Prerelease: true, PublishedAt: published},
	}, "beta")
	if !ok || selected.TagName != "v2.0.0" {
		t.Fatalf("selectRelease() = (%q, %v), want stable tag on a publication-time tie", selected.TagName, ok)
	}
}

func TestDevelCandidateMustBeOverOneHourNewerThanBuild(t *testing.T) {
	build := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	candidate := release{TagName: "devel", PublishedAt: build.Add(90 * time.Minute)}
	if !candidateIsNewer(candidate, "devel", []release{candidate}, build.Add(2*time.Hour), build) {
		t.Fatal("devel release more than one hour newer was rejected")
	}
	candidate.PublishedAt = build.Add(30 * time.Minute)
	if candidateIsNewer(candidate, "devel", []release{candidate}, build.Add(2*time.Hour), build) {
		t.Fatal("devel release within one hour was accepted")
	}
}

func mustMarshal(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}
