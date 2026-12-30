package config

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ReloadEvent contains one complete configuration snapshot. Values and Sources
// are nil when Err is non-nil; the receiver retains its last accepted snapshot.
type ReloadEvent struct {
	Values  map[string]any
	Sources map[string]ConfigSource
	Changed []string
}

// WatchFiles polls the config files and assets tree, loading a fresh snapshot
// after each observed change. Environment and flag overlays are reapplied above
// file layers. On a rejected reload, the callback receives no partial snapshot
// and must retain its own last-known-good snapshot. Callbacks run serially.
func WatchFiles(ctx context.Context, configDir, dataDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides, flagOverrides map[string]any, interval time.Duration, warn func(string), reload func(ReloadEvent, error)) error {
	if interval <= 0 {
		return fmt.Errorf("configuration watch interval must be positive")
	}
	if reload == nil {
		return fmt.Errorf("configuration reload callback is required")
	}
	assetsDir := filepath.Join(dataDir, "assets")
	previous, err := configurationFingerprint(configDir, assetsDir)
	if err != nil {
		return err
	}
	initialValues, _, err := LoadEffectiveWithSourcesStrict(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn)
	if err != nil {
		return err
	}
	previousDNSCredentials := dnsCredentialSnapshot(initialValues)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			current, err := configurationFingerprint(configDir, assetsDir)
			if err != nil {
				reload(ReloadEvent{}, err)
				continue
			}
			changed := changedFingerprintPaths(previous, current)
			if len(changed) == 0 {
				continue
			}
			values, sources, loadErr := LoadEffectiveWithSourcesStrict(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn)
			if loadErr != nil {
				reload(ReloadEvent{Changed: changed}, loadErr)
			} else {
				if currentDNSCredentials := dnsCredentialSnapshot(values); currentDNSCredentials != previousDNSCredentials {
					if invalidateErr := invalidateDNSCredentialValidation(); invalidateErr != nil {
						reload(ReloadEvent{Changed: changed}, fmt.Errorf("clearing DNS credential validation before configuration reload: %w", invalidateErr))
						previous = current
						continue
					}
					previousDNSCredentials = currentDNSCredentials
				}
				reload(ReloadEvent{Values: values, Sources: sources, Changed: changed}, nil)
			}
			previous = current
		}
	}
}

func configurationFingerprint(configDir, assetsDir string) (map[string][32]byte, error) {
	result := make(map[string][32]byte)
	for _, filePath := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "server.yaml"), filepath.Join(configDir, "secrets.yml")} {
		if err := fingerprintFile(result, filePath); err != nil {
			return nil, err
		}
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if _, err := os.Lstat(dropInDir); os.IsNotExist(err) {
		dropInDir = filepath.Join(configDir, "yaml.d")
	} else if err != nil {
		return nil, fmt.Errorf("checking configuration drop-in directory: %w", err)
	}
	if err := fingerprintTree(result, dropInDir); err != nil {
		return nil, err
	}
	if err := fingerprintTree(result, assetsDir); err != nil {
		return nil, err
	}
	return result, nil
}

func fingerprintTree(result map[string][32]byte, root string) error {
	err := filepath.WalkDir(root, func(filePath string, entry fs.DirEntry, walkErr error) error {
		if os.IsNotExist(walkErr) {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		return fingerprintFile(result, filePath)
	})
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("scanning configuration watch path %q: %w", root, err)
	}
	return nil
}

func fingerprintFile(result map[string][32]byte, filePath string) error {
	info, err := os.Lstat(filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking configuration watch path %q: %w", filePath, err)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%o:%o:", info.Mode().Type(), info.Mode().Perm())
	if info.Mode().IsRegular() {
		contents, err := os.ReadFile(filePath)
		if err != nil {
			return fmt.Errorf("reading configuration watch path %q: %w", filePath, err)
		}
		_, _ = hash.Write(contents)
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	result[filePath] = digest
	return nil
}

func changedFingerprintPaths(previous, current map[string][32]byte) []string {
	changedSet := make(map[string]struct{})
	for filePath, digest := range previous {
		if next, ok := current[filePath]; !ok || next != digest {
			changedSet[filePath] = struct{}{}
		}
	}
	for filePath, digest := range current {
		if previousDigest, ok := previous[filePath]; !ok || previousDigest != digest {
			changedSet[filePath] = struct{}{}
		}
	}
	changed := make([]string, 0, len(changedSet))
	for filePath := range changedSet {
		changed = append(changed, filePath)
	}
	sort.Strings(changed)
	return changed
}
