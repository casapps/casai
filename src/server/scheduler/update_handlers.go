package scheduler

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// CVEUpdater fetches NVD JSON 2.0 feeds without calling the rate-limited API.
type CVEUpdater struct {
	Directory string
	Source    string
	Client    *http.Client
	Now       func() time.Time
	Warn      func(string, ...any)
}

type nvdEnvelope struct {
	Vulnerabilities []struct {
		CVE json.RawMessage `json:"cve"`
	} `json:"vulnerabilities"`
}

type HTTPStatusError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPStatusError) Error() string { return fmt.Sprintf("HTTP status %d", e.Status) }

// Refresh updates changed yearly and modified feeds, merging records by id.
func (u *CVEUpdater) Refresh(ctx context.Context) error {
	if u == nil || u.Directory == "" || u.Source == "" {
		return errors.New("NVD update configuration is incomplete")
	}
	client := u.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	now := time.Now().UTC()
	if u.Now != nil {
		now = u.Now().UTC()
	}
	dir := filepath.Join(u.Directory, "feeds")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var records []json.RawMessage
	finalPath := filepath.Join(u.Directory, "nvd.json")
	markerPath := filepath.Join(u.Directory, ".last_updated")
	marker, markerErr := os.ReadFile(markerPath)
	updatedAt, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	firstLoad := markerErr != nil || fileMissingOrEmpty(finalPath)
	fullRefresh := firstLoad || now.Sub(updatedAt) > 7*24*time.Hour
	if firstLoad {
		for year := 2002; year <= now.Year(); year++ {
			feed, err := u.readFeed(ctx, client, dir, fmt.Sprint(year))
			if err != nil {
				return err
			}
			records = mergeNVD(records, feed)
		}
	} else {
		if fullRefresh {
			for year := 2002; year <= now.Year(); year++ {
				feed, err := u.readFeed(ctx, client, dir, fmt.Sprint(year))
				if err != nil {
					return err
				}
				records = mergeNVD(records, feed)
			}
		} else {
			currentRecords, err := readCVEArray(finalPath)
			if err != nil {
				return fmt.Errorf("read current NVD database: %w", err)
			}
			records = currentRecords
		}
	}
	feed, err := u.readFeed(ctx, client, dir, "modified")
	if err != nil {
		return err
	}
	records = mergeNVD(records, feed)
	valid := make([]json.RawMessage, 0, len(records))
	bad, first := 0, ""
	for _, record := range records {
		var item struct {
			ID        string `json:"id"`
			Published string `json:"published"`
			Modified  string `json:"lastModified"`
		}
		if json.Unmarshal(record, &item) != nil || item.ID == "" || !validNVDTime(item.Published) || !validNVDTime(item.Modified) {
			bad++
			if first == "" {
				_ = json.Unmarshal(record, &item)
				first = item.ID
			}
			continue
		}
		valid = append(valid, record)
	}
	if bad != 0 && u.Warn != nil {
		u.Warn("skipped malformed NVD records", "count", bad, "first_cve_id", first)
	}
	if len(valid) == 0 {
		return errors.New("NVD feeds contain no valid records")
	}
	data, err := json.Marshal(valid)
	if err != nil {
		return err
	}
	oldData, oldDataErr := os.ReadFile(finalPath)
	oldMarker, oldMarkerErr := os.ReadFile(markerPath)
	if oldDataErr != nil && !errors.Is(oldDataErr, os.ErrNotExist) {
		return fmt.Errorf("read prior NVD database: %w", oldDataErr)
	}
	if oldMarkerErr != nil && !errors.Is(oldMarkerErr, os.ErrNotExist) {
		return fmt.Errorf("read prior NVD freshness marker: %w", oldMarkerErr)
	}
	if err := writeUpdateFile(finalPath, data); err != nil {
		return errors.Join(err, restoreNVDFile(finalPath, oldData, oldDataErr))
	}
	if err := writeUpdateFile(markerPath, []byte(now.Format(time.RFC3339)+"\n")); err != nil {
		return errors.Join(err, restoreNVDFile(finalPath, oldData, oldDataErr), restoreNVDFile(markerPath, oldMarker, oldMarkerErr))
	}
	return nil
}

func (u *CVEUpdater) readFeed(ctx context.Context, client *http.Client, dir, name string) ([]json.RawMessage, error) {
	base := strings.TrimRight(u.Source, "/") + "/nvdcve-2.0-" + name
	meta, status, err := fetchLimited(ctx, client, base+".meta", 1<<20)
	if err != nil {
		return nil, fmt.Errorf("NVD %s metadata: %w", name, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("NVD %s metadata: %w", name, &HTTPStatusError{Status: status})
	}
	var checksum string
	for _, line := range strings.Split(string(meta), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), "sha256") {
			checksum = strings.TrimSpace(value)
		}
	}
	if len(checksum) != 64 {
		return nil, fmt.Errorf("NVD %s metadata has no valid sha256", name)
	}
	path := filepath.Join(dir, name+".json")
	if saved, err := os.ReadFile(path + ".sha256"); err == nil && strings.TrimSpace(string(saved)) == strings.ToLower(checksum) {
		if records, err := parseNVDFeedFile(path); err == nil {
			if err := validateNVDFeed(records); err == nil {
				return records, nil
			}
		}
	}
	compressed, status, err := fetchLimited(ctx, client, base+".json.gz", 512<<20)
	if err != nil {
		return nil, fmt.Errorf("NVD %s feed: %w", name, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("NVD %s feed: %w", name, &HTTPStatusError{Status: status})
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("NVD %s gzip: %w", name, err)
	}
	data, err := io.ReadAll(io.LimitReader(gz, 1<<30))
	closeErr := gz.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != strings.ToLower(checksum) {
		return nil, fmt.Errorf("NVD %s checksum mismatch", name)
	}
	var envelope nvdEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("NVD %s JSON: %w", name, err)
	}
	if len(envelope.Vulnerabilities) == 0 {
		return nil, fmt.Errorf("NVD %s feed contains no records", name)
	}
	records := make([]json.RawMessage, 0, len(envelope.Vulnerabilities))
	for _, item := range envelope.Vulnerabilities {
		records = append(records, item.CVE)
	}
	if err := validateNVDFeed(records); err != nil {
		return nil, fmt.Errorf("NVD %s feed: %w", name, err)
	}
	oldFeed, oldFeedErr := os.ReadFile(path)
	oldChecksum, oldChecksumErr := os.ReadFile(path + ".sha256")
	if oldFeedErr != nil && !errors.Is(oldFeedErr, os.ErrNotExist) {
		return nil, fmt.Errorf("read prior NVD %s feed: %w", name, oldFeedErr)
	}
	if oldChecksumErr != nil && !errors.Is(oldChecksumErr, os.ErrNotExist) {
		return nil, fmt.Errorf("read prior NVD %s checksum marker: %w", name, oldChecksumErr)
	}
	if err := writeUpdateFile(path, data); err != nil {
		return nil, errors.Join(err, restoreNVDFile(path, oldFeed, oldFeedErr))
	}
	if err := writeUpdateFile(path+".sha256", []byte(strings.ToLower(checksum)+"\n")); err != nil {
		return nil, errors.Join(err, restoreNVDFile(path, oldFeed, oldFeedErr), restoreNVDFile(path+".sha256", oldChecksum, oldChecksumErr))
	}
	return records, nil
}

func restoreNVDFile(path string, previous []byte, previousErr error) error {
	if previousErr == nil {
		return writeUpdateFile(path, previous)
	}
	if errors.Is(previousErr, os.ErrNotExist) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncUpdateDirectory(filepath.Dir(path))
	}
	return previousErr
}

func validateNVDFeed(records []json.RawMessage) error {
	if len(records) == 0 {
		return nil
	}
	for _, raw := range records {
		var item struct {
			ID        string `json:"id"`
			Published string `json:"published"`
			Modified  string `json:"lastModified"`
		}
		if json.Unmarshal(raw, &item) == nil && item.ID != "" && validNVDTime(item.Published) && validNVDTime(item.Modified) {
			return nil
		}
	}
	return errors.New("non-empty NVD feed has no valid records")
}

func fetchLimited(ctx context.Context, client *http.Client, address string, limit int64) ([]byte, int, error) {
	var lastErr error
	lastStatus := 0
	for attempt := 0; attempt < 4; attempt++ {
		lastStatus = 0
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, 0, err
		}
		response, err := client.Do(req)
		retryAfter := time.Duration(0)
		hasRetryAfter := false
		if err != nil {
			lastErr = err
		} else {
			lastStatus = response.StatusCode
			retryAfter, hasRetryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
			data, readErr := io.ReadAll(io.LimitReader(response.Body, limit+1))
			closeErr := response.Body.Close()
			if readErr == nil && closeErr == nil && int64(len(data)) <= limit && response.StatusCode == http.StatusOK {
				return data, response.StatusCode, nil
			}
			if readErr != nil {
				lastErr = readErr
			} else if closeErr != nil {
				lastErr = closeErr
			} else if int64(len(data)) > limit {
				lastErr = errors.New("response exceeds size limit")
			} else {
				lastErr = &HTTPStatusError{Status: response.StatusCode, RetryAfter: retryAfter}
			}
		}
		if attempt == 3 || !retryableHTTP(lastStatus, err) {
			return nil, lastStatus, lastErr
		}
		wait := time.Second * time.Duration(1<<attempt)
		if wait > 30*time.Second {
			wait = 30 * time.Second
		}
		wait = wait/2 + time.Duration(rand.Int63n(int64(wait/2)+1))
		if hasRetryAfter {
			wait = retryAfter
		}
		if deadline, ok := ctx.Deadline(); ok && time.Now().Add(wait).After(deadline) {
			return nil, lastStatus, lastErr
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, lastStatus, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastStatus, lastErr
}

func retryableHTTP(status int, err error) bool {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false
		}
		var networkError net.Error
		return errors.As(err, &networkError)
	}
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	trimmed := strings.TrimSpace(value)
	if seconds, err := strconv.ParseUint(trimmed, 10, 64); err == nil {
		maxSeconds := uint64((time.Duration(1<<63 - 1)) / time.Second)
		if seconds > maxSeconds {
			return time.Duration(1<<63 - 1), true
		}
		return time.Duration(seconds) * time.Second, true
	} else if trimmed != "" {
		digitsOnly := true
		for _, digit := range trimmed {
			if digit < '0' || digit > '9' {
				digitsOnly = false
				break
			}
		}
		if digitsOnly {
			return time.Duration(1<<63 - 1), true
		}
	}
	if date, err := http.ParseTime(value); err == nil {
		if date.Before(now) {
			return 0, true
		}
		return date.Sub(now), true
	}
	return 0, false
}

func readCVEArray(path string) ([]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var records []json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, err
	}
	return records, nil
}

func fileMissingOrEmpty(path string) bool {
	info, err := os.Stat(path)
	return err != nil || !info.Mode().IsRegular() || info.Size() == 0
}

func parseNVDFeedFile(path string) ([]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var envelope nvdEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	records := make([]json.RawMessage, 0, len(envelope.Vulnerabilities))
	for _, row := range envelope.Vulnerabilities {
		records = append(records, row.CVE)
	}
	return records, nil
}

func mergeNVD(groups ...[]json.RawMessage) []json.RawMessage {
	byID := make(map[string]json.RawMessage)
	order := make([]string, 0)
	for _, group := range groups {
		for _, raw := range group {
			var item struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &item) != nil || item.ID == "" {
				continue
			}
			if _, ok := byID[item.ID]; !ok {
				order = append(order, item.ID)
			}
			byID[item.ID] = raw
		}
	}
	result := make([]json.RawMessage, 0, len(order))
	for _, id := range order {
		result = append(result, byID[id])
	}
	return result
}

func validNVDTime(value string) bool {
	if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return true
	}
	_, err := time.ParseInLocation("2006-01-02T15:04:05.999", value, time.UTC)
	return err == nil
}

func writeUpdateFile(path string, data []byte) (resultErr error) {
	if len(data) == 0 {
		return errors.New("refusing empty update data")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	temp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	keep := false
	closed := false
	defer func() {
		if !keep {
			if !closed {
				resultErr = errors.Join(resultErr, f.Close())
			}
			if err := os.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	closed = true
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	keep = true
	return syncUpdateDirectory(filepath.Dir(path))
}

// TrivyUpdater pulls the configured OCI image and extracts its database layer.
type TrivyUpdater struct {
	Directory string
	Source    string
	Client    *http.Client
	Now       func() time.Time
}

type ociManifest struct {
	Layers []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
	} `json:"layers"`
}
type trivyMetadata struct {
	NextUpdate time.Time `json:"NextUpdate"`
}

// Refresh skips a current database and replaces both database files only after
// the layer has been downloaded, decompressed, and validated.
func (u *TrivyUpdater) Refresh(ctx context.Context) error {
	if u == nil || u.Directory == "" || u.Source == "" {
		return errors.New("trivy update configuration is incomplete")
	}
	now := time.Now().UTC()
	if u.Now != nil {
		now = u.Now().UTC()
	}
	parent := filepath.Dir(u.Directory)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	stage := filepath.Join(parent, "."+filepath.Base(u.Directory)+".new")
	old := filepath.Join(parent, "."+filepath.Base(u.Directory)+".old")
	if err := recoverTrivyDirectory(u.Directory, stage, old); err != nil {
		return err
	}
	if trivyDatabaseCurrent(u.Directory, now) {
		return nil
	}
	registry, repository, tag, err := parseOCIReference(u.Source)
	if err != nil {
		return err
	}
	client := u.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	tokenURL := "https://" + registry + "/token?" + url.Values{"scope": {"repository:" + repository + ":pull"}, "service": {registry}}.Encode()
	tokenData, status, err := fetchLimited(ctx, client, tokenURL, 1<<20)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("trivy registry token: %w", &HTTPStatusError{Status: status})
	}
	var token struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(tokenData, &token); err != nil {
		return err
	}
	if token.Token == "" {
		token.Token = token.AccessToken
	}
	if token.Token == "" {
		return errors.New("trivy registry returned no pull token")
	}
	manifestURL := "https://" + registry + "/v2/" + repository + "/manifests/" + url.PathEscape(tag)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token.Token)
	request.Header.Set("Accept", "application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	manifestData, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	readErr = errors.Join(readErr, response.Body.Close())
	if readErr != nil {
		return readErr
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("trivy OCI manifest: %w", &HTTPStatusError{Status: response.StatusCode})
	}
	var manifest ociManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return err
	}
	var digest string
	for _, layer := range manifest.Layers {
		if layer.MediaType == "application/vnd.aquasec.trivy.db.layer.v1.tar+gzip" {
			digest = layer.Digest
			break
		}
	}
	if !validOCISHA256(digest) {
		return errors.New("trivy OCI manifest has no database layer")
	}
	blobURL := "https://" + registry + "/v2/" + repository + "/blobs/" + url.PathEscape(digest)
	blobRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, blobURL, nil)
	if err != nil {
		return err
	}
	blobRequest.Header.Set("Authorization", "Bearer "+token.Token)
	blobResponse, err := client.Do(blobRequest)
	if err != nil {
		return err
	}
	compressed, readErr := io.ReadAll(io.LimitReader(blobResponse.Body, 512<<20))
	readErr = errors.Join(readErr, blobResponse.Body.Close())
	if readErr != nil {
		return readErr
	}
	if blobResponse.StatusCode != http.StatusOK {
		return fmt.Errorf("trivy OCI layer: %w", &HTTPStatusError{Status: blobResponse.StatusCode})
	}
	actual := sha256.Sum256(compressed)
	if hex.EncodeToString(actual[:]) != strings.TrimPrefix(digest, "sha256:") {
		return errors.New("trivy OCI layer digest mismatch")
	}
	gz, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return err
	}
	archive := tar.NewReader(gz)
	extracted := map[string][]byte{}
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.Join(err, gz.Close())
		}
		name := header.Name
		if name != "trivy.db" && name != "metadata.json" {
			continue
		}
		if _, exists := extracted[name]; exists {
			return errors.Join(fmt.Errorf("duplicate Trivy layer entry %q", name), gz.Close())
		}
		if header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > 512<<20 {
			return errors.Join(fmt.Errorf("invalid Trivy layer entry %q", name), gz.Close())
		}
		data, err := io.ReadAll(io.LimitReader(archive, header.Size+1))
		if err != nil {
			return errors.Join(err, gz.Close())
		}
		if int64(len(data)) != header.Size {
			return errors.Join(errors.New("short Trivy layer entry"), gz.Close())
		}
		extracted[name] = data
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if len(extracted["trivy.db"]) == 0 || len(extracted["metadata.json"]) == 0 {
		return errors.New("trivy database layer is incomplete")
	}
	var metadata trivyMetadata
	if err := json.Unmarshal(extracted["metadata.json"], &metadata); err != nil || metadata.NextUpdate.IsZero() {
		return errors.New("trivy metadata is invalid")
	}
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	for name, data := range extracted {
		if err := writeUpdateFile(filepath.Join(stage, name), data); err != nil {
			return errors.Join(err, os.RemoveAll(stage))
		}
	}
	return swapTrivyDirectory(u.Directory, stage, old, now)
}

func trivyDatabaseCurrent(directory string, now time.Time) bool {
	databaseInfo, err := os.Lstat(filepath.Join(directory, "trivy.db"))
	if err != nil || !databaseInfo.Mode().IsRegular() || databaseInfo.Mode()&os.ModeSymlink != 0 || databaseInfo.Size() == 0 {
		return false
	}
	metadata, err := os.ReadFile(filepath.Join(directory, "metadata.json"))
	if err != nil {
		return false
	}
	var current trivyMetadata
	if json.Unmarshal(metadata, &current) != nil || !current.NextUpdate.After(now) {
		return false
	}
	marker, err := os.ReadFile(filepath.Join(directory, ".last_updated"))
	if err != nil {
		return false
	}
	_, err = time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	return err == nil
}

func validOCISHA256(digest string) bool {
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:"))
	return err == nil
}

func recoverTrivyDirectory(final, stage, old string) error {
	finalInfo, finalErr := os.Lstat(final)
	oldInfo, oldErr := os.Lstat(old)
	if finalErr != nil && !errors.Is(finalErr, os.ErrNotExist) {
		return finalErr
	}
	if oldErr != nil && !errors.Is(oldErr, os.ErrNotExist) {
		return oldErr
	}
	if finalErr == nil && (!finalInfo.IsDir() || finalInfo.Mode()&os.ModeSymlink != 0) {
		return errors.New("trivy database path is not a real directory")
	}
	if oldErr == nil && (!oldInfo.IsDir() || oldInfo.Mode()&os.ModeSymlink != 0) {
		return errors.New("trivy recovery path is not a real directory")
	}
	if errors.Is(finalErr, os.ErrNotExist) && oldErr == nil {
		if err := os.Rename(old, final); err != nil {
			return err
		}
		return syncUpdateDirectory(filepath.Dir(final))
	}
	if finalErr == nil && oldErr == nil {
		marker, err := os.ReadFile(filepath.Join(final, ".last_updated"))
		_, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
		if err == nil && parseErr == nil {
			return os.RemoveAll(old)
		}
		if err := os.RemoveAll(final); err != nil {
			return err
		}
		if err := os.Rename(old, final); err != nil {
			return err
		}
		return syncUpdateDirectory(filepath.Dir(final))
	}
	return nil
}

func swapTrivyDirectory(final, stage, old string, now time.Time) error {
	finalInfo, err := os.Lstat(final)
	hasOld := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, os.RemoveAll(stage))
	}
	if hasOld && (!finalInfo.IsDir() || finalInfo.Mode()&os.ModeSymlink != 0) {
		return errors.Join(errors.New("trivy database path is not a real directory"), os.RemoveAll(stage))
	}
	if hasOld {
		if err := os.Rename(final, old); err != nil {
			return errors.Join(err, os.RemoveAll(stage))
		}
	}
	if err := os.Rename(stage, final); err != nil {
		var restoreErr error
		if hasOld {
			restoreErr = os.Rename(old, final)
		}
		return errors.Join(err, restoreErr, os.RemoveAll(stage))
	}
	if err := syncUpdateDirectory(filepath.Dir(final)); err != nil {
		return errors.Join(err, rollbackTrivyDirectory(final, stage, old, hasOld))
	}
	if err := writeUpdateFile(filepath.Join(final, ".last_updated"), []byte(now.Format(time.RFC3339)+"\n")); err != nil {
		return errors.Join(err, rollbackTrivyDirectory(final, stage, old, hasOld))
	}
	if hasOld {
		return os.RemoveAll(old)
	}
	return nil
}

func rollbackTrivyDirectory(final, stage, old string, hadOld bool) error {
	if err := os.Rename(final, stage); err != nil {
		return err
	}
	if hadOld {
		if err := os.Rename(old, final); err != nil {
			return errors.Join(err, os.Rename(stage, final))
		}
	}
	return errors.Join(syncUpdateDirectory(filepath.Dir(final)), os.RemoveAll(stage))
}

func parseOCIReference(reference string) (registry, repository, tag string, err error) {
	reference = strings.TrimPrefix(reference, "https://")
	parts := strings.SplitN(reference, "/", 2)
	if len(parts) != 2 || parts[0] == "" {
		return "", "", "", errors.New("invalid Trivy OCI reference")
	}
	registry, remainder := parts[0], parts[1]
	tag = "latest"
	if index := strings.LastIndex(remainder, ":"); index >= 0 {
		tag, remainder = remainder[index+1:], remainder[:index]
	}
	if registry == "" || remainder == "" || tag == "" {
		return "", "", "", errors.New("invalid Trivy OCI reference")
	}
	return registry, remainder, tag, nil
}
