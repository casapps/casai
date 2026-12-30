package server

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/casapps/casai/src/config"
)

// ConfigSnapshot is an immutable copy of the values active in the process and
// the source layer that supplied each value.
type ConfigSnapshot struct {
	Values  map[string]any
	Sources map[string]config.ConfigSource
}

// ConfigApplyResult describes the active snapshot after one serialized reload.
type ConfigApplyResult struct {
	Snapshot               ConfigSnapshot
	LiveChanged            []string
	GracefulReloadRequired []string
	RestartRequired        []string
	PendingRestart         bool
}

// ConfigState owns the last accepted active snapshot and the latest requested
// snapshot. Call Snapshot to obtain a defensive copy for readers.
type ConfigState struct {
	mu      sync.RWMutex
	active  ConfigSnapshot
	desired ConfigSnapshot
}

// NewConfigState creates state from the successfully loaded startup snapshot.
func NewConfigState(initial config.ReloadEvent) (*ConfigState, error) {
	if len(initial.Values) == 0 || initial.Sources == nil {
		return nil, errors.New("initial configuration snapshot is incomplete")
	}
	snapshot := cloneConfigSnapshot(ConfigSnapshot{Values: initial.Values, Sources: initial.Sources})
	return &ConfigState{active: snapshot, desired: cloneConfigSnapshot(snapshot)}, nil
}

// Snapshot returns a defensive copy of the current active configuration.
func (state *ConfigState) Snapshot() ConfigSnapshot {
	state.mu.RLock()
	defer state.mu.RUnlock()
	return cloneConfigSnapshot(state.active)
}

// PendingRestart returns the changed settings that remain inactive until the
// process restarts.
func (state *ConfigState) PendingRestart() []string {
	state.mu.RLock()
	defer state.mu.RUnlock()
	changed := changedConfigKeys(state.active.Values, state.desired.Values)
	pending := make([]string, 0, len(changed))
	for _, key := range changed {
		if isRestartRequiredConfigKey(key) {
			pending = append(pending, key)
		}
	}
	return pending
}

// Apply serializes a reload, preserving active values for restart-required
// changes. A rejected reload leaves both active and desired state untouched.
func (state *ConfigState) Apply(event config.ReloadEvent, reloadErr error) (ConfigApplyResult, error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if reloadErr != nil {
		return ConfigApplyResult{}, fmt.Errorf("configuration reload rejected: %w", reloadErr)
	}
	if len(event.Values) == 0 || event.Sources == nil {
		return ConfigApplyResult{}, errors.New("configuration reload returned an incomplete snapshot")
	}

	requested := cloneConfigSnapshot(ConfigSnapshot{Values: event.Values, Sources: event.Sources})
	previous := state.active
	active := cloneConfigSnapshot(requested)
	changed := changedConfigKeys(previous.Values, requested.Values)
	for _, key := range changed {
		if isRestartRequiredConfigKey(key) {
			restoreConfigPath(active.Values, previous.Values, key)
			restoreConfigSource(active.Sources, previous.Sources, key)
		}
	}
	liveChanged := make([]string, 0, len(changed))
	gracefulChanged := make([]string, 0)
	for _, key := range changed {
		if isGracefulReloadConfigKey(key) {
			gracefulChanged = append(gracefulChanged, key)
		} else if !isRestartRequiredConfigKey(key) {
			liveChanged = append(liveChanged, key)
		}
	}

	state.active = active
	state.desired = requested
	pending := make([]string, 0)
	for _, key := range changedConfigKeys(state.active.Values, state.desired.Values) {
		if isRestartRequiredConfigKey(key) {
			pending = append(pending, key)
		}
	}
	return ConfigApplyResult{
		Snapshot:               cloneConfigSnapshot(state.active),
		LiveChanged:            liveChanged,
		GracefulReloadRequired: gracefulChanged,
		RestartRequired:        append([]string(nil), pending...),
		PendingRestart:         len(pending) > 0,
	}, nil
}

func isRestartRequiredConfigKey(key string) bool {
	switch key {
	case "server.port", "server.address", "server.mode", "server.daemonize", "server.pid", "web.enabled", "config.dir", "data.dir", "cache.dir", "log.dir", "backup.dir", "log.audit.group", "log.audit.file":
		return true
	}
	return strings.HasPrefix(key, "db.") || strings.HasPrefix(key, "ssl.") && !strings.HasPrefix(key, "ssl.letsencrypt.")
}

func isGracefulReloadConfigKey(key string) bool {
	if key == "server.baseurl" || strings.HasPrefix(key, "logging.") {
		return true
	}
	if key == "limit.read_timeout" || key == "limit.write_timeout" || key == "limit.idle_timeout" {
		return true
	}
	if strings.HasPrefix(key, "log.") && key != "log.level" && (strings.HasSuffix(key, ".file") || strings.HasSuffix(key, ".type") || key == "log.custom" || strings.HasSuffix(key, ".custom")) {
		return true
	}
	return false
}

func changedConfigKeys(left, right map[string]any) []string {
	leftFlat := flattenConfigValues(left, "", make(map[string]any))
	rightFlat := flattenConfigValues(right, "", make(map[string]any))
	keys := make(map[string]struct{}, len(leftFlat)+len(rightFlat))
	for key := range leftFlat {
		keys[key] = struct{}{}
	}
	for key := range rightFlat {
		keys[key] = struct{}{}
	}
	changed := make([]string, 0)
	for key := range keys {
		leftValue, leftOK := leftFlat[key]
		rightValue, rightOK := rightFlat[key]
		if leftOK != rightOK || !reflect.DeepEqual(leftValue, rightValue) {
			changed = append(changed, key)
		}
	}
	sort.Strings(changed)
	return changed
}

func flattenConfigValues(values map[string]any, prefix string, result map[string]any) map[string]any {
	for key, value := range values {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if nested, ok := value.(map[string]any); ok && len(nested) > 0 {
			flattenConfigValues(nested, fullKey, result)
		} else {
			result[fullKey] = value
		}
	}
	return result
}

func restoreConfigPath(target, source map[string]any, dotted string) {
	segments := strings.Split(dotted, ".")
	value, found := configValueAtPath(source, segments)
	parent := target
	for _, segment := range segments[:len(segments)-1] {
		nested, ok := parent[segment].(map[string]any)
		if !ok {
			nested = make(map[string]any)
			parent[segment] = nested
		}
		parent = nested
	}
	leaf := segments[len(segments)-1]
	if found {
		parent[leaf] = cloneConfigValue(value)
	} else {
		delete(parent, leaf)
	}
}

func restoreConfigSource(target, source map[string]config.ConfigSource, dotted string) {
	if original, ok := source[dotted]; ok {
		target[dotted] = original
	} else {
		delete(target, dotted)
	}
}

func configValueAtPath(values map[string]any, segments []string) (any, bool) {
	var current any = values
	for _, segment := range segments {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = mapping[segment]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func cloneConfigSnapshot(snapshot ConfigSnapshot) ConfigSnapshot {
	return ConfigSnapshot{Values: cloneConfigMap(snapshot.Values), Sources: cloneConfigSources(snapshot.Sources)}
}

func cloneConfigMap(values map[string]any) map[string]any {
	cloned := make(map[string]any, len(values))
	for key, value := range values {
		cloned[key] = cloneConfigValue(value)
	}
	return cloned
}

func cloneConfigValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneConfigMap(typed)
	case []any:
		cloned := make([]any, len(typed))
		for index, item := range typed {
			cloned[index] = cloneConfigValue(item)
		}
		return cloned
	default:
		return value
	}
}

func cloneConfigSources(sources map[string]config.ConfigSource) map[string]config.ConfigSource {
	cloned := make(map[string]config.ConfigSource, len(sources))
	for key, source := range sources {
		cloned[key] = source
	}
	return cloned
}
