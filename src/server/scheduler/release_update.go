package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type release struct {
	TagName     string    `json:"tag_name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
}

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}
type releaseWithAssets struct {
	Assets []releaseAsset `json:"assets"`
}

// CheckReleaseChannel resolves a channel using release ordering and deferral.
func CheckReleaseChannel(ctx context.Context, client *http.Client, apiURL, channel, current string, deferDuration time.Duration, now time.Time, buildEpoch ...time.Time) (string, bool, error) {
	if channel != "stable" && channel != "beta" && channel != "devel" {
		return "", false, fmt.Errorf("invalid update channel %q", channel)
	}
	if apiURL == "" {
		return "", false, errors.New("GitHub release API URL is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	releases, err := fetchReleases(ctx, client, apiURL)
	if err != nil {
		return "", false, err
	}
	eligible := make([]release, 0, len(releases))
	for _, item := range releases {
		if item.Draft || !releaseMatchesChannel(item, channel) {
			continue
		}
		if channel != "devel" && deferDuration > 0 && now.Sub(item.PublishedAt) < deferDuration {
			continue
		}
		eligible = append(eligible, item)
	}
	candidate, ok := selectRelease(eligible, channel)
	if !ok {
		return current, false, nil
	}
	if !candidateIsNewer(candidate, current, releases, now, firstTime(buildEpoch)) {
		return current, false, nil
	}
	return candidate.TagName, normalizeTag(candidate.TagName) != normalizeTag(current), nil
}

// ReleaseVersionIsNewer verifies a selected release against the current build.
func ReleaseVersionIsNewer(ctx context.Context, client *http.Client, apiURL, channel, current, candidate string, now, buildEpoch time.Time) (bool, error) {
	if channel != "stable" && channel != "beta" && channel != "devel" {
		return false, fmt.Errorf("invalid update channel %q", channel)
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	releases, err := fetchReleases(ctx, client, apiURL)
	if err != nil {
		return false, err
	}
	for _, item := range releases {
		if item.Draft || normalizeTag(item.TagName) != normalizeTag(candidate) || !releaseMatchesChannel(item, channel) {
			continue
		}
		return candidateIsNewer(item, current, releases, now, buildEpoch), nil
	}
	return false, nil
}

func fetchReleases(ctx context.Context, client *http.Client, endpoint string) ([]release, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	var all []release
	for page := 1; page <= 20; page++ {
		query := parsed.Query()
		query.Set("per_page", "100")
		query.Set("page", strconv.Itoa(page))
		parsed.RawQuery = query.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		response, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			return nil, errors.Join(fmt.Errorf("GitHub releases returned HTTP %d", response.StatusCode), response.Body.Close())
		}
		var pageRows []release
		err = json.NewDecoder(response.Body).Decode(&pageRows)
		err = errors.Join(err, response.Body.Close())
		if err != nil {
			return nil, err
		}
		all = append(all, pageRows...)
		if len(pageRows) < 100 {
			return all, nil
		}
	}
	return nil, errors.New("GitHub release history exceeds pagination limit")
}

func selectRelease(releases []release, channel string) (release, bool) {
	if len(releases) == 0 {
		return release{}, false
	}
	if channel == "stable" {
		var best release
		found := false
		for _, item := range releases {
			if validStable(normalizeTag(item.TagName)) && (!found || compareStable(item.TagName, best.TagName) > 0) {
				best, found = item, true
			}
		}
		return best, found
	}
	if channel == "beta" {
		var stable, beta release
		hasStable, hasBeta := false, false
		for _, item := range releases {
			if validStable(normalizeTag(item.TagName)) && (!hasStable || compareStable(item.TagName, stable.TagName) > 0) {
				stable, hasStable = item, true
			}
			if isBeta(item.TagName) && (!hasBeta || compareBeta(item, beta) > 0) {
				beta, hasBeta = item, true
			}
		}
		if !hasStable {
			return beta, hasBeta
		}
		if !hasBeta {
			return stable, hasStable
		}
		if beta.PublishedAt.After(stable.PublishedAt) {
			return beta, true
		}
		return stable, true
	}
	best := releases[0]
	for _, item := range releases[1:] {
		if item.PublishedAt.After(best.PublishedAt) {
			best = item
		}
	}
	return best, true
}

func candidateIsNewer(candidate release, current string, releases []release, now, buildEpoch time.Time) bool {
	if normalizeTag(candidate.TagName) == normalizeTag(current) && normalizeTag(candidate.TagName) != "devel" {
		return false
	}
	if normalizeTag(candidate.TagName) == "devel" {
		var baseline time.Time
		if normalizeTag(current) != "devel" {
			baseline = releasePublished(current, releases)
		}
		if baseline.IsZero() {
			baseline = buildEpoch
		}
		return !baseline.IsZero() && candidate.PublishedAt.After(baseline.Add(time.Hour))
	}
	if validStable(normalizeTag(candidate.TagName)) && validStable(normalizeTag(current)) {
		return compareStable(candidate.TagName, current) > 0
	}
	if isBeta(candidate.TagName) && isBeta(current) {
		candidateKind, currentKind := betaKind(candidate.TagName), betaKind(current)
		if candidateKind == currentKind {
			return compareBetaTags(candidate.TagName, current) > 0
		}
	}
	baseline := releasePublished(current, releases)
	if baseline.IsZero() {
		baseline = buildEpoch
	}
	return !baseline.IsZero() && candidate.PublishedAt.After(baseline)
}

func releasePublished(tag string, releases []release) time.Time {
	for _, item := range releases {
		if normalizeTag(item.TagName) == normalizeTag(tag) {
			return item.PublishedAt
		}
	}
	return time.Time{}
}

func releaseMatchesChannel(item release, channel string) bool {
	tag := normalizeTag(item.TagName)
	stable := !item.Prerelease && validStable(tag)
	beta := item.Prerelease && isBeta(tag)
	switch channel {
	case "stable":
		return stable
	case "beta":
		return stable || beta
	default:
		return stable || beta || tag == "devel"
	}
}

func normalizeTag(tag string) string { return strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V") }

func validStable(tag string) bool {
	parts := strings.Split(tag, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, ch := range part {
			if ch < '0' || ch > '9' {
				return false
			}
		}
	}
	for _, part := range parts {
		if len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	return true
}

func compareStable(a, b string) int {
	left, right := strings.Split(normalizeTag(a), "."), strings.Split(normalizeTag(b), ".")
	if !validStable(normalizeTag(a)) || !validStable(normalizeTag(b)) {
		return strings.Compare(normalizeTag(a), normalizeTag(b))
	}
	for i := range left {
		if order := compareDecimal(left[i], right[i]); order != 0 {
			return order
		}
	}
	return 0
}

func compareDecimal(a, b string) int {
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}

func isBeta(tag string) bool {
	if !strings.HasSuffix(normalizeTag(tag), "-beta") {
		return false
	}
	core := strings.TrimSuffix(normalizeTag(tag), "-beta")
	if len(core) == 14 {
		_, err := time.Parse("20060102150405", core)
		return err == nil
	}
	return validStable(core)
}
func betaKind(tag string) string {
	core := strings.TrimSuffix(normalizeTag(tag), "-beta")
	if len(core) == 14 {
		if _, err := time.Parse("20060102150405", core); err == nil {
			return "timestamp"
		}
	}
	return "semver"
}
func compareBeta(a, b release) int {
	if betaKind(a.TagName) == betaKind(b.TagName) {
		return compareBetaTags(a.TagName, b.TagName)
	}
	if a.PublishedAt.Before(b.PublishedAt) {
		return -1
	}
	if a.PublishedAt.After(b.PublishedAt) {
		return 1
	}
	return 0
}
func compareBetaTags(a, b string) int {
	a, b = strings.TrimSuffix(normalizeTag(a), "-beta"), strings.TrimSuffix(normalizeTag(b), "-beta")
	if len(a) == 14 && len(b) == 14 {
		return strings.Compare(a, b)
	}
	return compareStable(a, b)
}

func firstTime(values []time.Time) time.Time {
	if len(values) > 0 {
		return values[0]
	}
	return time.Time{}
}

// StageRelease verifies and stages the platform binary from an official GitHub release.
func StageRelease(ctx context.Context, client *http.Client, apiBase, version, directory string) error {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	base, err := url.Parse(apiBase)
	if err != nil {
		return err
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/tags/" + url.PathEscape(version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return errors.Join(fmt.Errorf("GitHub release lookup returned HTTP %d", response.StatusCode), response.Body.Close())
	}
	var item releaseWithAssets
	err = json.NewDecoder(response.Body).Decode(&item)
	err = errors.Join(err, response.Body.Close())
	if err != nil {
		return err
	}
	binaryName := "casai-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	assets := make(map[string]string, len(item.Assets))
	for _, asset := range item.Assets {
		assets[asset.Name] = asset.URL
	}
	binaryURL, checksumURL := assets[binaryName], assets["sha256.txt"]
	if binaryURL == "" || checksumURL == "" {
		return errors.New("release is missing the platform binary or sha256.txt")
	}
	checksums, err := downloadAsset(ctx, client, checksumURL, 4<<20)
	if err != nil {
		return fmt.Errorf("download release checksums: %w", err)
	}
	var expected string
	for _, line := range bytes.Split(checksums, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 2 && string(fields[1]) == binaryName {
			expected = string(fields[0])
			break
		}
	}
	if len(expected) != 64 {
		return errors.New("sha256.txt has no valid checksum for the platform binary")
	}
	binary, err := downloadAsset(ctx, client, binaryURL, 1<<30)
	if err != nil {
		return fmt.Errorf("download release binary: %w", err)
	}
	digest := sha256.Sum256(binary)
	if hex.EncodeToString(digest[:]) != strings.ToLower(expected) {
		return errors.New("release binary checksum mismatch")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return fmt.Errorf("inspect update staging directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("update staging directory is not a real directory")
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return fmt.Errorf("protect update staging directory: %w", err)
	}
	basePath := filepath.Join(directory, "casai.new")
	if err := removeStagedRelease(basePath); err != nil {
		return fmt.Errorf("clear prior staged release: %w", err)
	}
	if err := writeUpdateFile(basePath, binary); err != nil {
		return errors.Join(fmt.Errorf("write staged release binary: %w", err), removeStagedRelease(basePath))
	}
	if err := writeUpdateFile(basePath+".sha256", []byte(strings.ToLower(expected)+"\n")); err != nil {
		return errors.Join(fmt.Errorf("write staged release checksum: %w", err), removeStagedRelease(basePath))
	}
	if err := writeUpdateFile(basePath+".version", []byte(version+"\n")); err != nil {
		return errors.Join(fmt.Errorf("write staged release selector: %w", err), removeStagedRelease(basePath))
	}
	return nil
}

// DiscardStagedRelease removes the staged binary and its metadata files.
func DiscardStagedRelease(directory string) error {
	return removeStagedRelease(filepath.Join(directory, "casai.new"))
}

func removeStagedRelease(basePath string) error {
	var cleanupErrors []error
	for _, path := range []string{basePath + ".version", basePath + ".sha256", basePath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("remove staged release file %s: %w", filepath.Base(path), err))
		}
	}
	return errors.Join(cleanupErrors...)
}

// VerifyOfficialReleaseDigest obtains the selected release's published checksum
// independently of the untrusted update staging directory.
func VerifyOfficialReleaseDigest(ctx context.Context, client *http.Client, apiBase, version, binaryName string, data []byte) error {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	base, err := url.Parse(apiBase)
	if err != nil {
		return err
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/tags/" + url.PathEscape(version)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		return errors.Join(fmt.Errorf("GitHub release lookup returned HTTP %d", response.StatusCode), response.Body.Close())
	}
	var item releaseWithAssets
	err = json.NewDecoder(response.Body).Decode(&item)
	err = errors.Join(err, response.Body.Close())
	if err != nil {
		return err
	}
	var checksumURL string
	for _, asset := range item.Assets {
		if asset.Name == "sha256.txt" {
			checksumURL = asset.URL
			break
		}
	}
	if checksumURL == "" {
		return errors.New("release has no sha256.txt")
	}
	checksums, err := downloadAsset(ctx, client, checksumURL, 4<<20)
	if err != nil {
		return err
	}
	var expected string
	for _, line := range bytes.Split(checksums, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) == 2 && string(fields[1]) == binaryName {
			expected = string(fields[0])
			break
		}
	}
	if len(expected) != 64 {
		return errors.New("official checksum is missing for the platform binary")
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != strings.ToLower(expected) {
		return errors.New("protected update checksum does not match the official release")
	}
	return nil
}

func downloadAsset(ctx context.Context, client *http.Client, address string, limit int64) (data []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("asset returned HTTP %d", response.StatusCode)
	}
	data, err = io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("release asset exceeds size limit")
	}
	return data, nil
}
