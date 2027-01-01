package geoip

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang"
)

const (
	maxDatabaseBytes = 128 << 20
	staleAfter       = 21 * 24 * time.Hour
)

type databaseSource struct {
	id           string
	filename     string
	databaseType string
	probeIP      net.IP
}

type retryableRefreshError struct{ err error }

func (err retryableRefreshError) Error() string { return err.err.Error() }
func (err retryableRefreshError) Unwrap() error { return err.err }
func (retryableRefreshError) Retryable() bool   { return true }

var databaseSources = []databaseSource{
	{id: "asn", filename: "origin-asn.mmdb", databaseType: "ASN (compat=GeoLite2-ASN)", probeIP: net.ParseIP("8.8.8.8")},
	{id: "country", filename: "user-country.mmdb", databaseType: "Country (compat=GeoLite2-Country)", probeIP: net.ParseIP("8.8.8.8")},
	{id: "city_ipv4", filename: "dbip-city-ipv4.mmdb", databaseType: "city ipv4", probeIP: net.ParseIP("8.8.8.8")},
	{id: "city_ipv6", filename: "dbip-city-ipv6.mmdb", databaseType: "city ipv6", probeIP: net.ParseIP("2001:4860:4860::8888")},
}

type DatabaseStatus struct {
	ID           string
	File         string
	DatabaseType string
	BuildEpoch   uint
	Size         int64
	UpdatedAt    time.Time
	Status       string
	Error        error
}

type Manager struct {
	directory    string
	client       *http.Client
	userAgent    string
	now          func() time.Time
	refreshMu    sync.Mutex
	mu           sync.RWMutex
	readers      map[string]*maxminddb.Reader
	statuses     map[string]DatabaseStatus
	warnMu       sync.Mutex
	lastWarn     time.Time
	sourceWarned map[string]time.Time
}

func NewManager(directory string, client *http.Client, userAgents ...string) (*Manager, error) {
	if strings.TrimSpace(directory) == "" {
		return nil, errors.New("GeoIP directory is required")
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(request *http.Request, _ []*http.Request) error {
			host := strings.ToLower(request.URL.Hostname())
			if request.URL.Scheme != "https" || (host != "github.com" && host != "release-assets.githubusercontent.com") {
				return errors.New("GeoIP redirect must remain HTTPS")
			}
			return nil
		}}
	}
	userAgent := "casai/devel"
	if len(userAgents) > 0 && strings.TrimSpace(userAgents[0]) != "" {
		userAgent = userAgents[0]
	}
	manager := &Manager{directory: directory, client: client, userAgent: userAgent, now: time.Now, readers: make(map[string]*maxminddb.Reader), statuses: make(map[string]DatabaseStatus), sourceWarned: make(map[string]time.Time)}
	for _, source := range databaseSources {
		manager.statuses[source.id] = DatabaseStatus{ID: source.id, Status: "degraded"}
		if err := manager.openExisting(source); err != nil && !errors.Is(err, os.ErrNotExist) {
			manager.statuses[source.id] = DatabaseStatus{ID: source.id, Status: "degraded", Error: err}
		}
	}
	return manager, nil
}

func (manager *Manager) Refresh(ctx context.Context) error {
	if manager == nil {
		return errors.New("GeoIP manager is unavailable")
	}
	if err := os.MkdirAll(manager.directory, 0o700); err != nil {
		return fmt.Errorf("create GeoIP directory: %w", err)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	manager.refreshMu.Lock()
	defer manager.refreshMu.Unlock()
	var failures []error
	for _, source := range databaseSources {
		if err := manager.refreshOne(ctx, source); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", source.id, err))
		}
	}
	return errors.Join(failures...)
}

func (manager *Manager) refreshOne(ctx context.Context, source databaseSource) error {
	url := "https://github.com/sapics/ip-location-db/releases/download/latest/" + source.filename
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		manager.setStatus(source.id, "error", err)
		return err
	}
	request.Header.Set("User-Agent", manager.userAgent)
	response, err := manager.client.Do(request)
	if err != nil {
		manager.setStatus(source.id, "degraded", err)
		return retryableRefreshError{err: fmt.Errorf("download failed: %w", err)}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		status := "degraded"
		permanent := response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone
		configurationFailure := response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusMethodNotAllowed
		if permanent || configurationFailure {
			status = "error"
			manager.warnSourceFailure(source, response.StatusCode, permanent)
		}
		err = fmt.Errorf("download returned HTTP %d", response.StatusCode)
		manager.setStatus(source.id, status, err)
		if !permanent && !configurationFailure {
			return retryableRefreshError{err: err}
		}
		return err
	}
	if response.ContentLength > maxDatabaseBytes {
		err = errors.New("database exceeds the size limit")
		manager.setStatus(source.id, "degraded", err)
		return err
	}
	temporary, err := os.CreateTemp(manager.directory, ".geoip-*.mmdb")
	if err != nil {
		manager.setStatus(source.id, "degraded", err)
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		manager.setStatus(source.id, "degraded", err)
		return err
	}
	written, copyErr := io.Copy(temporary, io.LimitReader(response.Body, maxDatabaseBytes+1))
	if copyErr == nil && written > maxDatabaseBytes {
		copyErr = errors.New("database exceeds the size limit")
	}
	if copyErr == nil {
		copyErr = temporary.Sync()
	}
	closeErr := temporary.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		manager.setStatus(source.id, "degraded", copyErr)
		return copyErr
	}
	reader, err := validateDatabase(temporaryPath, source)
	if err != nil {
		manager.setStatus(source.id, "degraded", err)
		return err
	}
	finalPath := filepath.Join(manager.directory, source.filename)
	marker := filepath.Join(manager.directory, source.id+".last_updated")
	if err := replaceDatabaseAndMarker(temporaryPath, finalPath, marker, manager.now().UTC()); err != nil {
		_ = reader.Close()
		manager.setStatus(source.id, "degraded", err)
		return err
	}
	manager.mu.Lock()
	previous := manager.readers[source.id]
	manager.readers[source.id] = reader
	manager.statuses[source.id] = databaseStatus(source, reader, finalPath, manager.now().UTC(), "ok", nil)
	manager.mu.Unlock()
	if previous != nil {
		_ = previous.Close()
	}
	return nil
}

func (manager *Manager) warnSourceFailure(source databaseSource, status int, gone bool) {
	if manager == nil {
		return
	}
	now := manager.now().UTC()
	manager.warnMu.Lock()
	if manager.sourceWarned == nil {
		manager.sourceWarned = make(map[string]time.Time)
	}
	if previous := manager.sourceWarned[source.id]; !previous.IsZero() && now.Sub(previous) < 24*time.Hour {
		manager.warnMu.Unlock()
		return
	}
	manager.sourceWarned[source.id] = now
	manager.warnMu.Unlock()
	message := fmt.Sprintf("Data source %s configuration failure: HTTP %d for %s", source.id, status, "https://github.com/sapics/ip-location-db/releases/download/latest/"+source.filename)
	if gone {
		message = fmt.Sprintf("Data source %s is gone: HTTP %d for %s", source.id, status, "https://github.com/sapics/ip-location-db/releases/download/latest/"+source.filename)
	}
	slog.Default().Warn(message)
}

func (manager *Manager) openExisting(source databaseSource) error {
	path := filepath.Join(manager.directory, source.filename)
	reader, err := validateDatabase(path, source)
	if err != nil {
		return err
	}
	markerPath := filepath.Join(manager.directory, source.id+".last_updated")
	marker, err := os.ReadFile(markerPath)
	if err != nil {
		manager.readers[source.id] = reader
		manager.statuses[source.id] = databaseStatus(source, reader, path, time.Time{}, "degraded", err)
		return nil
	}
	updatedAt, status, err := parseFreshnessMarker(marker, manager.now())
	if err != nil {
		manager.readers[source.id] = reader
		manager.statuses[source.id] = databaseStatus(source, reader, path, time.Time{}, "degraded", err)
		return nil
	}
	manager.readers[source.id] = reader
	manager.statuses[source.id] = databaseStatus(source, reader, path, updatedAt, status, nil)
	return nil
}

func parseFreshnessMarker(marker []byte, now time.Time) (time.Time, string, error) {
	updatedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	if err != nil || updatedAt.After(now.Add(24*time.Hour)) {
		return time.Time{}, "degraded", errors.New("GeoIP update marker is invalid")
	}
	status := "ok"
	if now.Sub(updatedAt) > staleAfter {
		status = "degraded"
	}
	return updatedAt, status, nil
}

func databaseStatus(source databaseSource, reader *maxminddb.Reader, path string, updated time.Time, state string, statusErr error) DatabaseStatus {
	status := DatabaseStatus{ID: source.id, File: source.filename, Status: state, UpdatedAt: updated, Error: statusErr}
	if reader != nil {
		status.DatabaseType = reader.Metadata.DatabaseType
		status.BuildEpoch = reader.Metadata.BuildEpoch
	}
	if info, err := os.Stat(path); err == nil {
		status.Size = info.Size()
	}
	return status
}

func validateDatabase(path string, source databaseSource) (*maxminddb.Reader, error) {
	reader, err := maxminddb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open MMDB: %w", err)
	}
	metadata := reader.Metadata
	if metadata.DatabaseType != source.databaseType || metadata.BuildEpoch == 0 || metadata.BuildEpoch > uint(time.Now().Add(24*time.Hour).Unix()) || metadata.NodeCount == 0 || (metadata.RecordSize != 24 && metadata.RecordSize != 28 && metadata.RecordSize != 32) {
		_ = reader.Close()
		return nil, errors.New("MMDB metadata is invalid")
	}
	var record map[string]any
	if err := reader.Lookup(source.probeIP, &record); err != nil {
		_ = reader.Close()
		return nil, fmt.Errorf("MMDB known-address lookup failed: %w", err)
	}
	return reader, nil
}

func replaceDatabaseAndMarker(stagedPath, finalPath, markerPath string, updated time.Time) error {
	return replaceDatabaseAndMarkerWithRename(stagedPath, finalPath, markerPath, updated, os.Rename)
}

func replaceDatabaseAndMarkerWithRename(stagedPath, finalPath, markerPath string, updated time.Time, rename func(string, string) error) error {
	if rename == nil {
		return errors.New("GeoIP database rename operation is unavailable")
	}
	backupPath, hadPrevious, err := snapshotDatabase(finalPath)
	if err != nil {
		return fmt.Errorf("preserve previous GeoIP database: %w", err)
	}
	keepBackup := false
	if hadPrevious {
		defer func() {
			if !keepBackup {
				_ = os.Remove(backupPath)
			}
		}()
	}
	if err := rename(stagedPath, finalPath); err != nil {
		return err
	}
	if err := writeMarker(markerPath, updated); err != nil {
		rollbackErr := restoreDatabaseWithRename(finalPath, backupPath, hadPrevious, rename)
		if hadPrevious && rollbackErr != nil {
			keepBackup = true
		}
		return errors.Join(fmt.Errorf("write GeoIP freshness marker: %w", err), rollbackErr)
	}
	return nil
}

func snapshotDatabase(path string) (string, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("existing GeoIP database is not a regular file")
	}
	source, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = source.Close() }()
	backup, err := os.CreateTemp(filepath.Dir(path), ".geoip-previous-*")
	if err != nil {
		return "", false, err
	}
	backupPath := backup.Name()
	if err := backup.Chmod(info.Mode().Perm()); err != nil {
		_ = backup.Close()
		_ = os.Remove(backupPath)
		return "", false, err
	}
	if _, err := io.Copy(backup, source); err != nil {
		_ = backup.Close()
		_ = os.Remove(backupPath)
		return "", false, err
	}
	if err := backup.Sync(); err != nil {
		_ = backup.Close()
		_ = os.Remove(backupPath)
		return "", false, err
	}
	if err := backup.Close(); err != nil {
		_ = os.Remove(backupPath)
		return "", false, err
	}
	return backupPath, true, nil
}

func restoreDatabaseWithRename(finalPath, backupPath string, hadPrevious bool, rename func(string, string) error) error {
	if !hadPrevious {
		if err := os.Remove(finalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove uncommitted GeoIP database: %w", err)
		}
		return nil
	}
	if err := rename(backupPath, finalPath); err != nil {
		return fmt.Errorf("restore previous GeoIP database: %w", err)
	}
	return nil
}

func writeMarker(path string, updated time.Time) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".geoip-marker-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := io.WriteString(temporary, updated.Format(time.RFC3339)+"\n"); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}

func (manager *Manager) setStatus(id, status string, err error) {
	manager.mu.Lock()
	current := manager.statuses[id]
	current.ID = id
	current.Status = status
	current.Error = err
	manager.statuses[id] = current
	manager.mu.Unlock()
}

func (manager *Manager) warnUnavailable(warnf func(string, ...any)) {
	if manager == nil || warnf == nil {
		return
	}
	manager.warnMu.Lock()
	defer manager.warnMu.Unlock()
	if !manager.lastWarn.IsZero() && manager.now().Sub(manager.lastWarn) < time.Minute {
		return
	}
	manager.lastWarn = manager.now()
	warnf("geoip_unavailable")
}

func (manager *Manager) Statuses() []DatabaseStatus {
	if manager == nil {
		return nil
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	statuses := make([]DatabaseStatus, 0, len(databaseSources))
	for _, source := range databaseSources {
		status, ok := manager.statuses[source.id]
		if !ok {
			status = DatabaseStatus{ID: source.id, Status: "degraded"}
		}
		status.File = source.filename
		status.DatabaseType = source.databaseType
		statuses = append(statuses, status)
	}
	return statuses
}

func (manager *Manager) Country(ip net.IP) (string, bool, error) {
	country, found, err := lookup(manager, "country", ip, func(reader *maxminddb.Reader) (string, error) {
		var record struct {
			Country struct {
				ISOCode string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
		}
		if err := reader.Lookup(ip, &record); err != nil {
			return "", err
		}
		country := strings.ToUpper(strings.TrimSpace(record.Country.ISOCode))
		if country == "" {
			return "", nil
		}
		return country, nil
	})
	return country, found && country != "", err
}

type ASNRecord struct {
	Number       uint   `maxminddb:"autonomous_system_number"`
	Organization string `maxminddb:"autonomous_system_organization"`
}

type CityRecord struct {
	City        string  `maxminddb:"city"`
	CountryCode string  `maxminddb:"country_code"`
	State1      string  `maxminddb:"state1"`
	State2      string  `maxminddb:"state2"`
	Postcode    string  `maxminddb:"postcode"`
	Latitude    float64 `maxminddb:"latitude"`
	Longitude   float64 `maxminddb:"longitude"`
	Timezone    string  `maxminddb:"timezone"`
}

func lookup[T any](manager *Manager, id string, ip net.IP, decode func(*maxminddb.Reader) (T, error)) (T, bool, error) {
	var zero T
	if manager == nil || ip == nil || isPrivateOrInternal(ip) {
		return zero, false, nil
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	reader := manager.readers[id]
	if reader == nil {
		return zero, false, errors.New("GeoIP database is unavailable")
	}
	result, err := decode(reader)
	if err != nil {
		return zero, false, err
	}
	return result, true, nil
}

func (manager *Manager) ASN(ip net.IP) (ASNRecord, bool, error) {
	return lookup(manager, "asn", ip, func(reader *maxminddb.Reader) (ASNRecord, error) {
		var record ASNRecord
		err := reader.Lookup(ip, &record)
		return record, err
	})
}

func (manager *Manager) City(ip net.IP) (CityRecord, bool, error) {
	id := "city_ipv6"
	if ip.To4() != nil {
		id = "city_ipv4"
	}
	return lookup(manager, id, ip, func(reader *maxminddb.Reader) (CityRecord, error) {
		var record CityRecord
		err := reader.Lookup(ip, &record)
		return record, err
	})
}

func isPrivateOrInternal(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func (manager *Manager) Close() error {
	if manager == nil {
		return nil
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	var failures []error
	for id, reader := range manager.readers {
		if err := reader.Close(); err != nil {
			failures = append(failures, fmt.Errorf("close %s MMDB: %w", id, err))
		}
		delete(manager.readers, id)
	}
	return errors.Join(failures...)
}
