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
	if err := writeUpdateFile(finalPath, data); err != nil {
		return err
	}
	if err := writeUpdateFile(markerPath, []byte(now.Format(time.RFC3339)+"\n")); err != nil {
		var restoreErr error
		if oldDataErr == nil {
			restoreErr = writeUpdateFile(finalPath, oldData)
		} else {
			restoreErr = os.Remove(finalPath)
		}
		if oldMarkerErr == nil {
			if markerErr := writeUpdateFile(markerPath, oldMarker); restoreErr == nil {
				restoreErr = markerErr
			}
		} else if markerErr := os.Remove(markerPath); markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) && restoreErr == nil {
			restoreErr = markerErr
		}
		return errors.Join(err, restoreErr)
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
	if err := writeUpdateFile(path, data); err != nil {
		return nil, err
	}
	if err := writeUpdateFile(path+".sha256", []byte(strings.ToLower(checksum)+"\n")); err != nil {
		var restoreErr error
		if oldFeedErr == nil {
			restoreErr = writeUpdateFile(path, oldFeed)
		} else {
			restoreErr = os.Remove(path)
		}
		if oldChecksumErr == nil {
			if markerErr := writeUpdateFile(path+".sha256", oldChecksum); restoreErr == nil {
				restoreErr = markerErr
			}
		} else if markerErr := os.Remove(path + ".sha256"); markerErr != nil && !errors.Is(markerErr, os.ErrNotExist) && restoreErr == nil {
			restoreErr = markerErr
		}
		return nil, errors.Join(err, restoreErr)
	}
	return records, nil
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
		if err != nil {
			lastErr = err
		} else {
			lastStatus = response.StatusCode
			retryAfter = parseRetryAfter(response.Header.Get("Retry-After"), time.Now())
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
		if retryAfter > 0 {
			wait = retryAfter
			if wait > 5*time.Minute {
				wait = 5 * time.Minute
			}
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
		return true
	}
	return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date.Sub(now)
	}
	return 0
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

func writeUpdateFile(path string, data []byte) error {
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
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
		_ = os.Remove(temp)
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(temp)
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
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
	return nil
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
	if metadata, err := os.ReadFile(filepath.Join(u.Directory, "metadata.json")); err == nil {
		var current trivyMetadata
		if json.Unmarshal(metadata, &current) == nil && current.NextUpdate.After(now) {
			return nil
		}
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
	if digest == "" {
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
	if strings.HasPrefix(digest, "sha256:") {
		actual := sha256.Sum256(compressed)
		if hex.EncodeToString(actual[:]) != strings.TrimPrefix(digest, "sha256:") {
			return errors.New("trivy OCI layer digest mismatch")
		}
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
	parent := filepath.Dir(u.Directory)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	stage := filepath.Join(parent, "."+filepath.Base(u.Directory)+".new")
	old := filepath.Join(parent, "."+filepath.Base(u.Directory)+".old")
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return err
	}
	for name, data := range extracted {
		if err := writeUpdateFile(filepath.Join(stage, name), data); err != nil {
			_ = os.RemoveAll(stage)
			return err
		}
	}
	if err := writeUpdateFile(filepath.Join(stage, ".last_updated"), []byte(now.Format(time.RFC3339)+"\n")); err != nil {
		_ = os.RemoveAll(stage)
		return err
	}
	_ = os.RemoveAll(old)
	if err := os.Rename(u.Directory, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = os.RemoveAll(stage)
		return err
	}
	if err := os.Rename(stage, u.Directory); err != nil {
		_ = os.Rename(old, u.Directory)
		_ = os.RemoveAll(stage)
		return err
	}
	return os.RemoveAll(old)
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
