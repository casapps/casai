package scheduler

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestParseRetryAfterPreservesServerDelay(t *testing.T) {
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{value: "0", want: 0},
		{value: "300", want: 5 * time.Minute},
		{value: "999999999999999999999999999999999999", want: time.Duration(1<<63 - 1)},
		{value: now.Add(10 * time.Minute).Format(http.TimeFormat), want: 10 * time.Minute},
		{value: now.Add(-time.Minute).Format(http.TimeFormat), want: 0},
	} {
		got, ok := parseRetryAfter(test.value, now)
		if !ok || got != test.want {
			t.Errorf("parseRetryAfter(%q) = (%s, %t), want (%s, true)", test.value, got, ok, test.want)
		}
	}
	if got, ok := parseRetryAfter("not a delay", now); ok || got != 0 {
		t.Errorf("parseRetryAfter(invalid) = (%s, %t), want (0, false)", got, ok)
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

func TestDiscardStagedReleaseRemovesBinaryAndMetadata(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"casai.new", "casai.new.sha256", "casai.new.version"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("staged"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := DiscardStagedRelease(directory); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"casai.new", "casai.new.sha256", "casai.new.version"} {
		if _, err := os.Lstat(filepath.Join(directory, name)); !os.IsNotExist(err) {
			t.Errorf("%s remains after staged release cleanup: %v", name, err)
		}
	}
}

func TestValidOCISHA256RejectsUnverifiedDigestForms(t *testing.T) {
	valid := "sha256:" + strings.Repeat("a", 64)
	if !validOCISHA256(valid) {
		t.Fatal("valid SHA-256 OCI digest was rejected")
	}
	for _, digest := range []string{"sha512:" + strings.Repeat("a", 128), "sha256:abc", "sha256:" + strings.Repeat("z", 64)} {
		if validOCISHA256(digest) {
			t.Errorf("invalid OCI digest was accepted: %q", digest)
		}
	}
}

func TestRecoverTrivyDirectoryRestoresOldAfterInterruptedSwap(t *testing.T) {
	parent := t.TempDir()
	final := filepath.Join(parent, "trivy")
	stage := filepath.Join(parent, ".trivy.new")
	old := filepath.Join(parent, ".trivy.old")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "trivy.db"), []byte("last good"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recoverTrivyDirectory(final, stage, old); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(final, "trivy.db"))
	if err != nil || string(data) != "last good" {
		t.Fatalf("recovered Trivy data = %q, %v", data, err)
	}
}

func TestTrivyFreshnessRequiresNonEmptyDatabaseAndMarker(t *testing.T) {
	directory := t.TempDir()
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if err := os.WriteFile(filepath.Join(directory, "trivy.db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "metadata.json"), []byte(`{"NextUpdate":"2027-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, ".last_updated"), []byte(now.Format(time.RFC3339)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !trivyDatabaseCurrent(directory, now) {
		t.Fatal("current Trivy database was not recognized")
	}
	if err := os.Remove(filepath.Join(directory, "trivy.db")); err != nil {
		t.Fatal(err)
	}
	if trivyDatabaseCurrent(directory, now) {
		t.Fatal("missing Trivy database was treated as current")
	}
}

func TestSwapTrivyDirectoryPublishesMarkerAfterReplacement(t *testing.T) {
	parent := t.TempDir()
	final := filepath.Join(parent, "trivy")
	stage := filepath.Join(parent, ".trivy.new")
	old := filepath.Join(parent, ".trivy.old")
	if err := os.Mkdir(final, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(final, "trivy.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "trivy.db"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if err := swapTrivyDirectory(final, stage, old, now); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(final, "trivy.db"))
	marker, markerErr := os.ReadFile(filepath.Join(final, ".last_updated"))
	if err != nil || markerErr != nil || string(data) != "new" || strings.TrimSpace(string(marker)) != now.Format(time.RFC3339) {
		t.Fatalf("published Trivy replacement = data %q marker %q errors (%v, %v)", data, marker, err, markerErr)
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

func TestCheckReleaseChannelDefersByDuration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.2.3","published_at":"2026-12-01T00:00:00Z"},{"tag_name":"v1.2.4","published_at":"2026-12-28T12:00:00Z"}]`))
	}))
	defer server.Close()
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	latest, available, err := CheckReleaseChannel(context.Background(), server.Client(), server.URL, "stable", "v1.2.2", 24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if latest != "v1.2.3" || !available {
		t.Fatalf("CheckReleaseChannel() = (%q, %v), want the newest release older than the 24-hour defer", latest, available)
	}
}

func TestReleaseVersionIsNewerAcceptsDeferredEligibleCandidate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.2.3","published_at":"2026-01-01T00:00:00Z"},{"tag_name":"v1.2.4","published_at":"2026-06-01T00:00:00Z"},{"tag_name":"v1.2.5","published_at":"2026-12-29T00:00:00Z"}]`))
	}))
	defer server.Close()
	isNewer, err := ReleaseVersionIsNewer(context.Background(), server.Client(), server.URL, "stable", "v1.2.3", "v1.2.4", time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), time.Time{})
	if err != nil || !isNewer {
		t.Fatalf("ReleaseVersionIsNewer() = (%v, %v), want (true, nil) for selected eligible candidate", isNewer, err)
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

func TestCVEUpdaterReadFeedVerifiesPersistsAndReusesCachedFeed(t *testing.T) {
	feed := []byte(`{"vulnerabilities":[{"cve":{"id":"CVE-2027-0001","published":"2027-01-01T00:00:00Z","lastModified":"2027-01-01T00:00:00Z"}}]}`)
	digest := sha256.Sum256(feed)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(feed); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	feedRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".meta") {
			_, _ = fmt.Fprintf(w, "sha256: %x\n", digest)
			return
		}
		feedRequests++
		_, _ = w.Write(compressed.Bytes())
	}))
	defer server.Close()
	directory := t.TempDir()
	updater := &CVEUpdater{Source: server.URL, Client: server.Client()}
	for attempt := 0; attempt < 2; attempt++ {
		records, err := updater.readFeed(context.Background(), server.Client(), directory, "2027")
		if err != nil {
			t.Fatalf("readFeed() attempt %d: %v", attempt+1, err)
		}
		if len(records) != 1 || !bytes.Equal(records[0], []byte(`{"id":"CVE-2027-0001","published":"2027-01-01T00:00:00Z","lastModified":"2027-01-01T00:00:00Z"}`)) {
			t.Fatalf("readFeed() records = %s", mustMarshal(records))
		}
	}
	if feedRequests != 1 {
		t.Fatalf("compressed feed requests = %d, want one cache miss", feedRequests)
	}
}

func TestCVEUpdateHelpersRejectInvalidFilesAndBoundResponses(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "updates", "feed.json")
	if !fileMissingOrEmpty(path) {
		t.Fatal("missing update file was not reported missing")
	}
	if err := writeUpdateFile(path, nil); err == nil {
		t.Fatal("empty update data was written")
	}
	if err := writeUpdateFile(path, []byte("[]")); err != nil {
		t.Fatal(err)
	}
	if fileMissingOrEmpty(path) {
		t.Fatal("non-empty update file was reported missing")
	}
	if _, err := readCVEArray(path); err != nil {
		t.Fatalf("readCVEArray() failed for valid JSON: %v", err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCVEArray(path); err == nil {
		t.Fatal("readCVEArray() accepted malformed JSON")
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := parseNVDFeedFile(path); err == nil {
		t.Fatal("parseNVDFeedFile() accepted malformed JSON")
	}
	if err := restoreNVDFile(path, nil, os.ErrNotExist); err != nil {
		t.Fatalf("restoreNVDFile() did not remove absent prior file: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("restored file still exists: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("too large"))
	}))
	defer server.Close()
	if _, status, err := fetchLimited(context.Background(), server.Client(), server.URL, 4); err == nil || status != http.StatusOK {
		t.Fatalf("oversized response = status %d, error %v", status, err)
	}
	if !retryableHTTP(http.StatusServiceUnavailable, nil) || retryableHTTP(http.StatusBadRequest, nil) {
		t.Fatal("retryableHTTP() misclassified an HTTP status")
	}
	if !retryableHTTP(0, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}) {
		t.Fatal("retryableHTTP() did not classify a network error as retryable")
	}
	for _, err := range []error{context.Canceled, context.DeadlineExceeded, errors.New("local validation failure")} {
		if retryableHTTP(0, err) {
			t.Errorf("retryableHTTP() classified %v as retryable", err)
		}
	}
}

func TestParseOCIReferenceValidatesRegistryRepositoryAndTag(t *testing.T) {
	for _, test := range []struct {
		input, registry, repository, tag string
	}{
		{"registry.example/team/trivy-db", "registry.example", "team/trivy-db", "latest"},
		{"https://registry.example/team/trivy-db:2027", "registry.example", "team/trivy-db", "2027"},
	} {
		registry, repository, tag, err := parseOCIReference(test.input)
		if err != nil || registry != test.registry || repository != test.repository || tag != test.tag {
			t.Errorf("parseOCIReference(%q) = (%q, %q, %q, %v)", test.input, registry, repository, tag, err)
		}
	}
	for _, input := range []string{"", "registry.example", "registry.example/", "registry.example/repo:"} {
		if _, _, _, err := parseOCIReference(input); err == nil {
			t.Errorf("parseOCIReference(%q) accepted an incomplete reference", input)
		}
	}
}

func mustMarshal(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}
