package backup

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// RestoreLimitsFromValues resolves configured restore size limits with the built-in defaults.
func RestoreLimitsFromValues(values map[string]any, warn func(string, ...any)) VerifyLimits {
	limits := VerifyLimits{MaxArchiveSize: 20 << 30, MaxExpandedSize: 50 << 30}
	for _, setting := range []struct {
		key      string
		fallback int64
		target   *int64
	}{
		{key: "max_archive_size", fallback: limits.MaxArchiveSize, target: &limits.MaxArchiveSize},
		{key: "max_expanded_size", fallback: limits.MaxExpandedSize, target: &limits.MaxExpandedSize},
	} {
		configured, exists := restoreValue(values, setting.key)
		if !exists || configured == nil {
			continue
		}
		value, ok := configured.(string)
		if !ok {
			*setting.target = setting.fallback
			if warn != nil {
				warn("invalid restore size limit ignored: key %s", "restore."+setting.key)
			}
			continue
		}
		parsed, err := ParseRestoreSize(value)
		if err != nil {
			*setting.target = setting.fallback
			if warn != nil {
				warn("invalid restore size limit ignored: key %s", "restore."+setting.key)
			}
			continue
		}
		*setting.target = parsed
	}
	return limits
}

// ParseRestoreSize parses one non-zero whole-number byte size.
func ParseRestoreSize(value string) (int64, error) {
	value = strings.TrimSpace(strings.ToUpper(value))
	if value == "" {
		return 0, errors.New("restore size is empty")
	}
	suffixes := []struct {
		suffix string
		factor int64
	}{
		{suffix: "TB", factor: 1 << 40}, {suffix: "T", factor: 1 << 40},
		{suffix: "GB", factor: 1 << 30}, {suffix: "G", factor: 1 << 30},
		{suffix: "MB", factor: 1 << 20}, {suffix: "M", factor: 1 << 20},
		{suffix: "KB", factor: 1 << 10}, {suffix: "K", factor: 1 << 10},
		{suffix: "B", factor: 1},
	}
	factor := int64(1)
	for _, suffix := range suffixes {
		if strings.HasSuffix(value, suffix.suffix) {
			factor = suffix.factor
			value = strings.TrimSpace(strings.TrimSuffix(value, suffix.suffix))
			break
		}
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number <= 0 || number > math.MaxInt64/factor {
		return 0, errors.New("restore size must be a positive whole number within range")
	}
	return number * factor, nil
}

func restoreValue(values map[string]any, key string) (any, bool) {
	if values == nil {
		return nil, false
	}
	section, ok := values["restore"].(map[string]any)
	if !ok {
		return nil, false
	}
	value, exists := section[key]
	return value, exists
}
