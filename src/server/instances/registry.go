package instances

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxRecordsPerUser = 64

var (
	errRegistryPersistence = errors.New("registry persistence unavailable")
	errRegistryLimit       = errors.New("instance limit reached")
	errRegistryDuplicate   = errors.New("duplicate live instance name")
	errRegistryNotFound    = errors.New("instance record not found")
)

type Record struct {
	Username  string `json:"username"`
	Name      string `json:"name"`
	Surface   string `json:"surface"`
	PID       int    `json:"pid"`
	Title     string `json:"title"`
	Version   string `json:"version"`
	Protocol  int    `json:"protocol"`
	BootID    string `json:"boot_id"`
	StartedAt string `json:"started_at"`
	State     string `json:"state"`
}

type TokenRecord struct {
	Name       string `json:"name"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt *int64 `json:"last_seen_at"`
}

type agentToken struct {
	Hash       string `json:"hash"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt *int64 `json:"last_seen_at"`
}

// TokenMirrorEvent contains only non-secret metadata synchronized to the web child.
type TokenMirrorEvent struct {
	Sequence   uint64 `json:"sequence"`
	Username   string `json:"username"`
	UID        string `json:"uid"`
	Scope      string `json:"scope"`
	Name       string `json:"name,omitempty"`
	Generation uint64 `json:"generation"`
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt *int64 `json:"last_seen_at"`
}

// SystemTokenIdentity is the broker-derived identity bound to an enabled token.
type SystemTokenIdentity struct {
	Username   string
	Generation uint64
}

type userTokens struct {
	WebHash         string                `json:"web_hash,omitempty"`
	WebGeneration   uint64                `json:"web_generation"`
	WebStatus       string                `json:"web_status"`
	WebCreatedAt    int64                 `json:"web_created_at,omitempty"`
	WebLastSeenAt   *int64                `json:"web_last_seen_at,omitempty"`
	AgentGeneration uint64                `json:"agent_generation"`
	Agents          map[string]agentToken `json:"agents,omitempty"`
}

type registryFile struct {
	Records            []Record              `json:"records"`
	Tokens             map[string]userTokens `json:"tokens"`
	MirrorSequence     uint64                `json:"mirror_sequence,omitempty"`
	MirrorOffered      uint64                `json:"mirror_offered,omitempty"`
	MirrorAcknowledged uint64                `json:"mirror_acknowledged,omitempty"`
	MirrorEvents       []TokenMirrorEvent    `json:"mirror_events,omitempty"`
}

type Registry struct {
	path               string
	bootID             string
	mu                 sync.Mutex
	records            []Record
	tokens             map[string]userTokens
	mirrorSequence     uint64
	mirrorOffered      uint64
	mirrorAcknowledged uint64
	mirrorEvents       []TokenMirrorEvent
}

func OpenRegistry(path string) (*Registry, error) {
	if path == "" {
		return nil, errors.New("registry path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create registry directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("protect registry directory: %w", err)
	}
	registry := &Registry{path: path, bootID: systemBootID(), tokens: make(map[string]userTokens)}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read instance registry: %w", err)
	}
	if err == nil {
		decodeErr := json.Unmarshal(data, &registryFile{})
		if len(data) > 0 && data[0] == '[' {
			decodeErr = json.Unmarshal(data, &registry.records)
		} else if decodeErr == nil {
			var stored registryFile
			decodeErr = json.Unmarshal(data, &stored)
			registry.records = stored.Records
			if stored.Tokens != nil {
				registry.tokens = stored.Tokens
			}
			registry.mirrorSequence = stored.MirrorSequence
			registry.mirrorOffered = stored.MirrorOffered
			registry.mirrorAcknowledged = stored.MirrorAcknowledged
			registry.mirrorEvents = stored.MirrorEvents
		}
		if decodeErr != nil {
			corruptPath := path + ".corrupt"
			if _, statErr := os.Stat(corruptPath); statErr == nil {
				return nil, errors.New("corrupt registry recovery file already exists")
			}
			if renameErr := os.Rename(path, corruptPath); renameErr != nil {
				return nil, fmt.Errorf("preserve damaged registry: %w", renameErr)
			}
			registry.records = nil
		} else {
			for index := range registry.records {
				if registry.records[index].BootID != registry.bootID || !processAlive(registry.records[index].PID) {
					registry.records[index].State = "gone"
				} else {
					registry.records[index].State = "unconfirmed"
				}
			}
		}
	}
	if err := registry.persist(); err != nil {
		return nil, err
	}
	return registry, nil
}

func (registry *Registry) Register(username string, record Record) (Record, error) {
	if err := validateRecord(username, record); err != nil {
		return Record{}, err
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	records := append([]Record(nil), registry.records...)
	for index, existing := range records {
		if existing.Username != username || !strings.EqualFold(existing.Name, record.Name) {
			continue
		}
		if existing.State == "live" {
			return Record{}, errRegistryDuplicate
		}
		if existing.State == "unconfirmed" {
			record.Username = username
			record.BootID = registry.bootID
			record.StartedAt = time.Now().UTC().Format(time.RFC3339)
			record.State = "live"
			records[index] = record
			if err := registry.persistRecords(records); err != nil {
				return Record{}, fmt.Errorf("%w: %v", errRegistryPersistence, err)
			}
			registry.records = records
			return record, nil
		}
	}
	userCount := 0
	for _, existing := range records {
		if existing.Username == username {
			userCount++
		}
	}
	if userCount >= maxRecordsPerUser {
		oldest := -1
		for index, existing := range records {
			if existing.Username == username && existing.State == "gone" && (oldest < 0 || existing.StartedAt < records[oldest].StartedAt) {
				oldest = index
			}
		}
		if oldest < 0 {
			return Record{}, errRegistryLimit
		}
		records = append(records[:oldest], records[oldest+1:]...)
	}
	record.Username = username
	record.BootID = registry.bootID
	record.StartedAt = time.Now().UTC().Format(time.RFC3339)
	record.State = "live"
	records = append(records, record)
	if err := registry.persistRecords(records); err != nil {
		return Record{}, fmt.Errorf("%w: %v", errRegistryPersistence, err)
	}
	registry.records = records
	return record, nil
}

func (registry *Registry) Heartbeat(username, name, title string) (Record, error) {
	if err := validateName(name); err != nil || len(title) > 256 {
		return Record{}, errors.New("invalid heartbeat")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	records := append([]Record(nil), registry.records...)
	for index := range records {
		record := &records[index]
		if record.Username == username && record.Name == name {
			record.Title = cleanTitle(title)
			record.State = "live"
			if err := registry.persistRecords(records); err != nil {
				return Record{}, fmt.Errorf("%w: %v", errRegistryPersistence, err)
			}
			registry.records = records
			return *record, nil
		}
	}
	return Record{}, errRegistryNotFound
}

func (registry *Registry) Deregister(username, name string) (bool, error) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	records := append([]Record(nil), registry.records...)
	for index, record := range records {
		if record.Username == username && record.Name == name {
			records = append(records[:index], records[index+1:]...)
			if err := registry.persistRecords(records); err != nil {
				return false, fmt.Errorf("%w: %v", errRegistryPersistence, err)
			}
			registry.records = records
			return true, nil
		}
	}
	return false, nil
}

func (registry *Registry) List(username string) []Record {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	result := make([]Record, 0)
	for _, record := range registry.records {
		if record.Username == username {
			result = append(result, record)
		}
	}
	sort.Slice(result, func(i, j int) bool {
		left, right := strings.ToLower(result[i].Name), strings.ToLower(result[j].Name)
		if left == right {
			return result[i].Name < result[j].Name
		}
		return left < right
	})
	return result
}

func (registry *Registry) SetToken(username, scope, name, hash string) (string, uint64, error) {
	return registry.setTokenForUID(username, "", scope, name, hash)
}

func (registry *Registry) setTokenForUID(username, uid, scope, name, hash string) (string, uint64, error) {
	if username == "" || (scope != "web" && scope != "agent") || !validTokenHash(hash) {
		return "", 0, errors.New("invalid token parameters")
	}
	if scope == "web" && name != "" || scope == "agent" && validateName(name) != nil {
		return "", 0, errors.New("invalid token parameters")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	for existingUsername, existing := range registry.tokens {
		if existing.WebStatus == "enabled" && existing.WebHash == hash && (existingUsername != username || scope != "web") {
			return "", 0, errors.New("token hash is already assigned")
		}
		for tokenName, token := range existing.Agents {
			if token.Hash == hash && (existingUsername != username || scope != "agent" || tokenName != name) {
				return "", 0, errors.New("token hash is already assigned")
			}
		}
	}
	tokens := cloneTokens(registry.tokens)
	entry := tokens[username]
	now := time.Now().Unix()
	var event TokenMirrorEvent
	if scope == "web" {
		if entry.WebHash == hash && entry.WebStatus == "enabled" && entry.WebGeneration > 0 {
			return scope, entry.WebGeneration, nil
		}
		entry.WebHash = hash
		entry.WebStatus = "enabled"
		entry.WebGeneration++
		if entry.WebCreatedAt == 0 {
			entry.WebCreatedAt = now
		}
		event = TokenMirrorEvent{Username: username, UID: uid, Scope: scope, Generation: entry.WebGeneration, Enabled: true, CreatedAt: entry.WebCreatedAt, LastSeenAt: entry.WebLastSeenAt}
	} else {
		if entry.Agents == nil {
			entry.Agents = make(map[string]agentToken)
		}
		if existing, ok := entry.Agents[name]; ok && existing.Hash == hash && existing.CreatedAt > 0 {
			return scope, entry.AgentGeneration, nil
		}
		entry.AgentGeneration++
		token := agentToken{Hash: hash, CreatedAt: now}
		entry.Agents[name] = token
		event = TokenMirrorEvent{Username: username, UID: uid, Scope: scope, Name: name, Generation: entry.AgentGeneration, Enabled: true, CreatedAt: token.CreatedAt, LastSeenAt: token.LastSeenAt}
	}
	tokens[username] = entry
	sequence := registry.mirrorSequence + 1
	event.Sequence = sequence
	events := append(append([]TokenMirrorEvent(nil), registry.mirrorEvents...), event)
	if err := registry.persistAll(registry.records, tokens, sequence, registry.mirrorOffered, registry.mirrorAcknowledged, events); err != nil {
		return "", 0, fmt.Errorf("%w: %v", errRegistryPersistence, err)
	}
	registry.tokens = tokens
	registry.mirrorSequence = sequence
	registry.mirrorEvents = events
	if scope == "web" {
		return scope, entry.WebGeneration, nil
	}
	return scope, entry.AgentGeneration, nil
}

func (registry *Registry) RevokeToken(username, scope, name string) (bool, uint64, error) {
	return registry.revokeTokenForUID(username, "", scope, name)
}

func (registry *Registry) revokeTokenForUID(username, uid, scope, name string) (bool, uint64, error) {
	if username == "" || (scope != "web" && scope != "agent") || scope == "web" && name != "" || scope == "agent" && validateName(name) != nil {
		return false, 0, errors.New("invalid token parameters")
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	tokens := cloneTokens(registry.tokens)
	entry := tokens[username]
	revoked := false
	var event TokenMirrorEvent
	if scope == "web" {
		if entry.WebHash == "" && entry.WebStatus == "disabled" && entry.WebGeneration > 0 {
			return false, entry.WebGeneration, nil
		}
		revoked = entry.WebHash != ""
		entry.WebHash = ""
		entry.WebStatus = "disabled"
		entry.WebGeneration++
		createdAt := entry.WebCreatedAt
		if createdAt == 0 {
			createdAt = time.Now().Unix()
		}
		event = TokenMirrorEvent{Username: username, UID: uid, Scope: scope, Generation: entry.WebGeneration, Enabled: false, CreatedAt: createdAt, LastSeenAt: entry.WebLastSeenAt}
	} else {
		_, revoked = entry.Agents[name]
		if !revoked {
			return false, entry.AgentGeneration, nil
		}
		token := entry.Agents[name]
		delete(entry.Agents, name)
		entry.AgentGeneration++
		event = TokenMirrorEvent{Username: username, UID: uid, Scope: scope, Name: name, Generation: entry.AgentGeneration, Enabled: false, CreatedAt: token.CreatedAt, LastSeenAt: token.LastSeenAt}
	}
	tokens[username] = entry
	sequence := registry.mirrorSequence + 1
	event.Sequence = sequence
	events := append(append([]TokenMirrorEvent(nil), registry.mirrorEvents...), event)
	if err := registry.persistAll(registry.records, tokens, sequence, registry.mirrorOffered, registry.mirrorAcknowledged, events); err != nil {
		return false, 0, fmt.Errorf("%w: %v", errRegistryPersistence, err)
	}
	registry.tokens = tokens
	registry.mirrorSequence = sequence
	registry.mirrorEvents = events
	if scope == "web" {
		return revoked, entry.WebGeneration, nil
	}
	return revoked, entry.AgentGeneration, nil
}

func (registry *Registry) ListTokens(username string) []TokenRecord {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	entry := registry.tokens[username]
	result := make([]TokenRecord, 0, len(entry.Agents))
	for name, token := range entry.Agents {
		result = append(result, TokenRecord{Name: name, CreatedAt: token.CreatedAt, LastSeenAt: token.LastSeenAt})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// ResolveSystemTokenHash returns identity only for an enabled broker-owned hash.
func (registry *Registry) ResolveSystemTokenHash(hash string) (SystemTokenIdentity, bool) {
	if !validTokenHash(hash) {
		return SystemTokenIdentity{}, false
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	var identity SystemTokenIdentity
	matched := 0
	for username, entry := range registry.tokens {
		candidate := 0
		if entry.WebStatus == "enabled" && entry.WebGeneration > 0 {
			candidate = subtle.ConstantTimeCompare([]byte(entry.WebHash), []byte(hash))
		}
		if candidate == 1 {
			identity = SystemTokenIdentity{Username: username, Generation: entry.WebGeneration}
			matched = 1
		}
	}
	return identity, matched == 1
}

func cloneTokens(source map[string]userTokens) map[string]userTokens {
	result := make(map[string]userTokens, len(source))
	for username, entry := range source {
		clone := entry
		clone.Agents = make(map[string]agentToken, len(entry.Agents))
		for name, token := range entry.Agents {
			clone.Agents[name] = token
		}
		result[username] = clone
	}
	return result
}

func validTokenHash(hash string) bool {
	if len(hash) != 64 || strings.ToLower(hash) != hash {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

func (registry *Registry) persist() error {
	return registry.persistRecords(registry.records)
}

func (registry *Registry) persistRecords(records []Record) error {
	return registry.persistState(records, registry.tokens)
}

func (registry *Registry) persistState(records []Record, tokens map[string]userTokens) error {
	return registry.persistAll(records, tokens, registry.mirrorSequence, registry.mirrorOffered, registry.mirrorAcknowledged, registry.mirrorEvents)
}

func (registry *Registry) persistAll(records []Record, tokens map[string]userTokens, sequence, offered, acknowledged uint64, events []TokenMirrorEvent) error {
	data, err := json.Marshal(registryFile{Records: records, Tokens: tokens, MirrorSequence: sequence, MirrorOffered: offered, MirrorAcknowledged: acknowledged, MirrorEvents: events})
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(registry.path), ".registry-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := os.Rename(temporaryPath, registry.path); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	directory, err := os.Open(filepath.Dir(registry.path))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func validateRecord(username string, record Record) error {
	if username == "" || validateName(record.Name) != nil || record.Surface == "" || record.PID < 1 || len(record.Title) > 256 || record.Version == "" || record.Protocol < 1 {
		return errors.New("invalid instance record")
	}
	return nil
}

func validateName(name string) error {
	if len(name) < 1 || len(name) > 64 {
		return errors.New("invalid instance name")
	}
	for _, r := range name {
		valid := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if !valid {
			return errors.New("invalid instance name")
		}
	}
	return nil
}

func cleanTitle(title string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, title)
}

func randomID() string {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(data[:])
}
