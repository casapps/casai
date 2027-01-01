package config

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// ParseDuration parses the duration units defined by AI.md. A bare whole
// number uses bareUnit; unit suffixes are case-insensitive.
func ParseDuration(value string, bareUnit time.Duration) (time.Duration, error) {
	text := strings.ToLower(strings.TrimSpace(value))
	if text == "" {
		return 0, errors.New("duration is empty")
	}
	unit := bareUnit
	for _, candidate := range []struct {
		suffix string
		unit   time.Duration
	}{
		{"month", 30 * 24 * time.Hour},
		{"mo", 30 * 24 * time.Hour},
		{"min", time.Minute},
		{"w", 7 * 24 * time.Hour},
		{"d", 24 * time.Hour},
		{"y", 365 * 24 * time.Hour},
		{"h", time.Hour},
		{"m", time.Minute},
		{"s", time.Second},
	} {
		if strings.HasSuffix(text, candidate.suffix) {
			text = strings.TrimSpace(strings.TrimSuffix(text, candidate.suffix))
			unit = candidate.unit
			break
		}
	}
	if unit <= 0 {
		return 0, errors.New("duration unit is missing")
	}
	amount, err := strconv.ParseInt(text, 10, 64)
	if err != nil || amount <= 0 || amount > math.MaxInt64/int64(unit) {
		return 0, errors.New("duration amount is invalid")
	}
	return time.Duration(amount) * unit, nil
}

// ParseBoundedDuration accepts a duration string or an integer in bareUnit.
func ParseBoundedDuration(value any, bareUnit, maximum time.Duration) (time.Duration, error) {
	if bareUnit <= 0 || maximum < 0 {
		return 0, errors.New("duration bounds are invalid")
	}
	var duration time.Duration
	switch actual := value.(type) {
	case string:
		if strings.TrimSpace(actual) == "0" {
			return 0, nil
		}
		var err error
		duration, err = ParseDuration(actual, bareUnit)
		if err != nil {
			return 0, err
		}
	case int:
		if actual < 0 || int64(actual) > int64(maximum/bareUnit) {
			return 0, errors.New("duration amount is outside the allowed range")
		}
		duration = time.Duration(actual) * bareUnit
	case int64:
		if actual < 0 || actual > int64(maximum/bareUnit) {
			return 0, errors.New("duration amount is outside the allowed range")
		}
		duration = time.Duration(actual) * bareUnit
	case float64:
		if actual < 0 || actual > float64(maximum/bareUnit) || actual != float64(int64(actual)) {
			return 0, errors.New("duration amount is outside the allowed range")
		}
		duration = time.Duration(int64(actual)) * bareUnit
	default:
		return 0, errors.New("duration value has an unsupported type")
	}
	if duration > maximum {
		return 0, errors.New("duration amount is outside the allowed range")
	}
	return duration, nil
}
