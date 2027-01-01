package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

const encryptedValuePrefix = "enc:v1:"

var dnsCredentialChangeHook struct {
	sync.RWMutex
	clear func() error
}

// SetDNSCredentialChangeHook installs the database invalidation callback.
func SetDNSCredentialChangeHook(clear func() error) {
	dnsCredentialChangeHook.Lock()
	dnsCredentialChangeHook.clear = clear
	dnsCredentialChangeHook.Unlock()
}

func invalidateDNSCredentialValidation() error {
	dnsCredentialChangeHook.RLock()
	clear := dnsCredentialChangeHook.clear
	dnsCredentialChangeHook.RUnlock()
	if clear == nil {
		return nil
	}
	return clear()
}

func isDNSCredentialSetting(key string) bool {
	return key == "ssl.letsencrypt.dns.provider" || strings.HasPrefix(key, "ssl.letsencrypt.dns.credentials.")
}

func dnsCredentialValueChanges(configDir, key string, next any) bool {
	values, _, err := LoadFilesWithSources(configDir, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		return true
	}
	segments := strings.Split(key, ".")
	var current any = values
	for _, segment := range segments {
		mapping, ok := current.(map[string]any)
		if !ok {
			return true
		}
		current, ok = mapping[segment]
		if !ok {
			return true
		}
	}
	if existing, ok := current.(string); ok && strings.HasPrefix(existing, encryptedValuePrefix) {
		security, _ := values["security"].(map[string]any)
		keyText, _ := security["encryption_key"].(string)
		keyBytes, decodeErr := base64.StdEncoding.DecodeString(keyText)
		if decodeErr != nil || len(keyBytes) != 32 {
			return true
		}
		plain, decryptErr := decryptConfigSecret(keyBytes, strings.TrimPrefix(existing, encryptedValuePrefix))
		if decryptErr != nil {
			return true
		}
		current = plain
	}
	return !reflect.DeepEqual(current, next)
}

// DNSCredentialFingerprint hashes the effective provider and credentials for
// change detection without persisting or logging any credential value.
func DNSCredentialFingerprint(provider string, credentials map[string]string) string {
	copyCredentials := make(map[string]string, len(credentials))
	for name, value := range credentials {
		if name != "DNSUPDATE_TSIG_FILE" {
			copyCredentials[name] = value
		}
	}
	encoded, _ := json.Marshal(struct {
		Provider string            `json:"provider"`
		Values   map[string]string `json:"values"`
	}{provider, copyCredentials})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func dnsCredentialSnapshot(values map[string]any) string {
	ssl, _ := values["ssl"].(map[string]any)
	letsEncrypt, _ := ssl["letsencrypt"].(map[string]any)
	dns, _ := letsEncrypt["dns"].(map[string]any)
	credentials := nestedStringMap(dns["credentials"])
	security, _ := values["security"].(map[string]any)
	keyText, _ := security["encryption_key"].(string)
	key, keyErr := base64.StdEncoding.DecodeString(keyText)
	if keyErr == nil && len(key) == 32 {
		for name, raw := range credentials {
			if value, ok := raw.(string); ok && strings.HasPrefix(value, encryptedValuePrefix) {
				if plain, err := decryptConfigSecret(key, strings.TrimPrefix(value, encryptedValuePrefix)); err == nil {
					credentials[name] = plain
				}
			}
		}
	}
	encoded, _ := json.Marshal(struct {
		Provider any            `json:"provider"`
		Values   map[string]any `json:"values"`
	}{dns["provider"], credentials})
	return string(encoded)
}

// ResolveDNSCredentials decrypts the DNS credential values in an already
// accepted configuration snapshot without creating keys or rewriting files.
func ResolveDNSCredentials(configDir string, values map[string]any) (map[string]string, error) {
	ssl, _ := values["ssl"].(map[string]any)
	letsEncrypt, _ := ssl["letsencrypt"].(map[string]any)
	dns, _ := letsEncrypt["dns"].(map[string]any)
	configured := nestedStringMap(dns["credentials"])
	security, _ := values["security"].(map[string]any)
	encodedKey, _ := security["encryption_key"].(string)
	var key []byte
	if encodedKey != "" {
		decoded, err := base64.StdEncoding.DecodeString(encodedKey)
		if err != nil || len(decoded) != 32 {
			return nil, errors.New("security.encryption_key must be base64 encoding of 32 bytes")
		}
		key = decoded
	}
	result := make(map[string]string, len(configured)+2)
	for name, raw := range configured {
		value, ok := raw.(string)
		if !ok {
			continue
		}
		if strings.HasPrefix(value, encryptedValuePrefix) {
			if len(key) != 32 {
				return nil, fmt.Errorf("cannot decrypt ssl.letsencrypt.dns.credentials.%s", name)
			}
			plain, err := decryptConfigSecret(key, strings.TrimPrefix(value, encryptedValuePrefix))
			if err != nil {
				return nil, fmt.Errorf("cannot decrypt ssl.letsencrypt.dns.credentials.%s", name)
			}
			value = plain
		}
		result[name] = value
	}
	if path := result["DNSUPDATE_TSIG_FILE"]; strings.TrimSpace(path) != "" {
		imported, err := ReadRFC2136KeyFile(configDir, result)
		if err != nil {
			return nil, fmt.Errorf("reading DNSUPDATE_TSIG_FILE: %w", err)
		}
		for name, value := range imported {
			if name == "DNSUPDATE_NAMESERVER" && result[name] != "" {
				continue
			}
			result[name] = value
		}
	}
	if result["DNSUPDATE_TSIG_KEY"] != "" && result["DNSUPDATE_TSIG_SECRET"] != "" && result["DNSUPDATE_TSIG_ALGORITHM"] == "" {
		result["DNSUPDATE_TSIG_ALGORITHM"] = "hmac-sha256."
	}
	return result, nil
}

// ReadRFC2136KeyFile reads one supported BIND or certbot key file without
// persisting imported values or changing the configuration.
func ReadRFC2136KeyFile(configDir string, credentials map[string]string) (map[string]string, error) {
	path := strings.TrimSpace(credentials["DNSUPDATE_TSIG_FILE"])
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(configDir, "ssl", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, errors.New("unreadable")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("not_regular_file")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("unreadable")
	}
	imported := make(map[string]string)
	if match := bindTSIGPattern.FindStringSubmatch(string(contents)); match != nil {
		algorithm, err := normalizeTSIGAlgorithm(match[2])
		if err != nil {
			return nil, err
		}
		imported["DNSUPDATE_TSIG_KEY"] = match[1]
		imported["DNSUPDATE_TSIG_SECRET"] = match[3]
		imported["DNSUPDATE_TSIG_ALGORITHM"] = algorithm
		return imported, nil
	}
	entries := make(map[string]string)
	for _, line := range strings.Split(string(contents), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.HasPrefix(strings.TrimSpace(key), "dns_rfc2136_") {
			entries[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	name, secret, server := entries["dns_rfc2136_name"], entries["dns_rfc2136_secret"], entries["dns_rfc2136_server"]
	if name == "" || secret == "" || server == "" {
		return nil, errors.New("invalid_format")
	}
	algorithm, err := normalizeTSIGAlgorithm(entries["dns_rfc2136_algorithm"])
	if err != nil {
		return nil, err
	}
	port := entries["dns_rfc2136_port"]
	if port == "" {
		port = "53"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, errors.New("invalid_port")
	}
	imported["DNSUPDATE_TSIG_KEY"] = name
	imported["DNSUPDATE_TSIG_SECRET"] = secret
	imported["DNSUPDATE_TSIG_ALGORITHM"] = algorithm
	if credentials["DNSUPDATE_NAMESERVER"] == "" {
		imported["DNSUPDATE_NAMESERVER"] = net.JoinHostPort(strings.Trim(server, "[]"), port)
	}
	return imported, nil
}

func nestedStringMap(value any) map[string]any {
	if values, ok := value.(map[string]any); ok {
		return values
	}
	return map[string]any{}
}

// EnsureEncryptionKey creates the first-run AES-256-GCM key in secrets.yml.
func EnsureEncryptionKey(configDir string) error {
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		return err
	}
	_, err = loadOrCreateEncryptionKey(configDir, values)
	return err
}

// LoadDNSCredentials moves writable operator-set credentials to secrets.yml
// before returning the effective values for the ACME provider constructor.
func LoadDNSCredentials(configDir string, warn func(string)) (map[string]string, error) {
	if err := MoveOperatorCredentialsToSecrets(configDir, warn); err != nil {
		return nil, err
	}
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), warn)
	if err != nil {
		return nil, err
	}
	return ResolveDNSCredentials(configDir, values)
}

// MoveOperatorCredentialsToSecrets stores credentials written to server.yml
// or a drop-in in secrets.yml, then removes them from their source file.
func MoveOperatorCredentialsToSecrets(configDir string, warn func(string)) error {
	values, sources, err := LoadFilesWithSources(configDir, DefaultValues(), ExplicitEmptyKeys(), warn)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(sources))
	for key := range sources {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		source := sources[key]
		if source.Kind != "file" {
			continue
		}
		value := lookupConfigValueAtPath(values, key)
		if !isConfigCredential(key, value) {
			continue
		}
		if err := preflightConfigSourceWrite(source.Name); err != nil {
			warnConfig(warn, fmt.Sprintf("credential %s in %s cannot be moved to secrets.yml because its source is not writable", key, source.Name))
			continue
		}
		if err := WriteEffectiveConfigValue(configDir, key, value, source); err != nil {
			return fmt.Errorf("moving credential %s to secrets.yml: %w", key, err)
		}
	}
	return nil
}

func lookupConfigValueAtPath(values map[string]any, dotted string) any {
	var current any = values
	for _, segment := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = mapping[segment]
	}
	return current
}

var bindTSIGPattern = regexp.MustCompile(`(?s)^\s*key\s+"?([^"\s]+)"?\s*\{\s*algorithm\s+([^;\s]+)\s*;\s*secret\s+"([^"]+)"\s*;\s*\}\s*;?\s*$`)

// ImportRFC2136KeyFile reads and imports one BIND or certbot RFC 2136 key file.
func ImportRFC2136KeyFile(configDir string, credentials map[string]string, warn func(string)) (map[string]string, error) {
	path := strings.TrimSpace(credentials["DNSUPDATE_TSIG_FILE"])
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(configDir, "ssl", path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, errors.New("unreadable")
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("not_regular_file")
	}
	if info.Mode().Perm()&0o077 != 0 {
		warnConfig(warn, fmt.Sprintf("DNSUPDATE_TSIG_FILE %q is readable by group or others", path))
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("unreadable")
	}
	imported := make(map[string]string)
	if match := bindTSIGPattern.FindStringSubmatch(string(contents)); match != nil {
		algorithm, err := normalizeTSIGAlgorithm(match[2])
		if err != nil {
			return nil, err
		}
		imported["DNSUPDATE_TSIG_KEY"] = match[1]
		imported["DNSUPDATE_TSIG_SECRET"] = match[3]
		imported["DNSUPDATE_TSIG_ALGORITHM"] = algorithm
	} else {
		entries := make(map[string]string)
		for _, line := range strings.Split(string(contents), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if ok && strings.HasPrefix(strings.TrimSpace(key), "dns_rfc2136_") {
				entries[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
			}
		}
		name, secret, server := entries["dns_rfc2136_name"], entries["dns_rfc2136_secret"], entries["dns_rfc2136_server"]
		if name == "" || secret == "" || server == "" {
			return nil, errors.New("invalid_format")
		}
		algorithm, err := normalizeTSIGAlgorithm(entries["dns_rfc2136_algorithm"])
		if err != nil {
			return nil, err
		}
		port := entries["dns_rfc2136_port"]
		if port == "" {
			port = "53"
		}
		if _, err := strconv.Atoi(port); err != nil {
			return nil, errors.New("invalid_port")
		}
		imported["DNSUPDATE_TSIG_KEY"] = name
		imported["DNSUPDATE_TSIG_SECRET"] = secret
		imported["DNSUPDATE_TSIG_ALGORITHM"] = algorithm
		if credentials["DNSUPDATE_NAMESERVER"] == "" {
			imported["DNSUPDATE_NAMESERVER"] = net.JoinHostPort(strings.Trim(server, "[]"), port)
		}
	}
	values, sources, err := LoadFilesWithSources(configDir, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		return nil, err
	}
	_ = values
	for name, value := range imported {
		if credentials[name] == value {
			continue
		}
		encodedValue := value
		if name == "DNSUPDATE_TSIG_SECRET" {
			security, _ := values["security"].(map[string]any)
			encoded, _ := security["encryption_key"].(string)
			key, decodeErr := base64.StdEncoding.DecodeString(encoded)
			if decodeErr != nil || len(key) != 32 {
				return nil, errors.New("encryption_key_unavailable")
			}
			encrypted, encryptErr := encryptConfigSecret(key, value)
			if encryptErr != nil {
				return nil, errors.New("encryption_failed")
			}
			encodedValue = encryptedValuePrefix + encrypted
		}
		dotted := "ssl.letsencrypt.dns.credentials." + name
		if err := WriteEffectiveConfigValue(configDir, dotted, encodedValue, sources[dotted]); err != nil {
			return nil, fmt.Errorf("persisting imported %s failed", name)
		}
	}
	return imported, nil
}

func normalizeTSIGAlgorithm(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.TrimSuffix(value, ".")
	value = strings.TrimPrefix(value, "hmac-")
	if value == "" || value == "md5" {
		return "", errors.New("unsupported_algorithm")
	}
	switch value {
	case "sha1", "sha224", "sha256", "sha384", "sha512":
		return "hmac-" + value + ".", nil
	default:
		return "", errors.New("unsupported_algorithm")
	}
}

func loadOrCreateEncryptionKey(configDir string, values map[string]any) ([]byte, error) {
	security, _ := values["security"].(map[string]any)
	encoded, _ := security["encryption_key"].(string)
	if encoded == "" {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		encoded = base64.StdEncoding.EncodeToString(key)
		if err := WriteConfigValue(filepath.Join(configDir, "secrets.yml"), "security.encryption_key", encoded, ""); err != nil {
			return nil, fmt.Errorf("writing generated encryption key: %w", err)
		}
		if err := WriteConfigValue(filepath.Join(configDir, "secrets.yml"), "security.encryption_key_version", 1, ""); err != nil {
			return nil, fmt.Errorf("writing encryption key version: %w", err)
		}
		return key, nil
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, errors.New("security.encryption_key must be base64 encoding of 32 bytes")
	}
	return key, nil
}

func encryptConfigSecret(key []byte, value string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(value), nil)
	return base64.StdEncoding.EncodeToString(append(nonce, sealed...)), nil
}

// EncryptAtRest encrypts one value using the shared enc:v1 AES-GCM format.
func EncryptAtRest(key []byte, value string) (string, error) {
	if len(key) != 32 {
		return "", errors.New("security.encryption_key must contain exactly 32 bytes")
	}
	encoded, err := encryptConfigSecret(key, value)
	if err != nil {
		return "", err
	}
	return encryptedValuePrefix + encoded, nil
}

func decryptConfigSecret(key []byte, encoded string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("encrypted value is truncated")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// DecryptAtRest decrypts one value written by EncryptAtRest.
func DecryptAtRest(key []byte, value string) (string, error) {
	if len(key) != 32 || !strings.HasPrefix(value, encryptedValuePrefix) {
		return "", errors.New("encrypted value or security.encryption_key is invalid")
	}
	return decryptConfigSecret(key, strings.TrimPrefix(value, encryptedValuePrefix))
}
