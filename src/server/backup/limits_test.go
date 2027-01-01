package backup

import (
	"math"
	"testing"
)

func TestParseRestoreSizeUsesBytesAndWholeUnitSuffixes(t *testing.T) {
	tests := []struct {
		value string
		want  int64
	}{
		{value: "20GB", want: 20 << 30},
		{value: "2g", want: 2 << 30},
		{value: "12MB", want: 12 << 20},
		{value: "2K", want: 2 << 10},
		{value: "4096B", want: 4096},
		{value: "4096", want: 4096},
	}
	for _, test := range tests {
		got, err := ParseRestoreSize(test.value)
		if err != nil || got != test.want {
			t.Errorf("ParseRestoreSize(%q) = (%d, %v), want %d", test.value, got, err, test.want)
		}
	}
}

func TestParseRestoreSizeRejectsInvalidAndOverflowingValues(t *testing.T) {
	for _, value := range []string{"", "0", "-1", "1.5GB", "1PB", "9223372036854775807GB"} {
		if got, err := ParseRestoreSize(value); err == nil || got != 0 {
			t.Errorf("ParseRestoreSize(%q) = (%d, %v), want error", value, got, err)
		}
	}
	if got, err := ParseRestoreSize("9223372036854775807B"); err != nil || got != math.MaxInt64 {
		t.Fatalf("maximum byte value = (%d, %v), want %d", got, err, int64(math.MaxInt64))
	}
}

func TestRestoreLimitsFromValuesWarnsAndUsesDefaults(t *testing.T) {
	warnings := 0
	limits := RestoreLimitsFromValues(map[string]any{
		"restore": map[string]any{"max_archive_size": "nonsense", "max_expanded_size": "0"},
	}, func(string, ...any) { warnings++ })
	if limits.MaxArchiveSize != 20<<30 || limits.MaxExpandedSize != 50<<30 || warnings != 2 {
		t.Fatalf("restore limits = %#v, warnings=%d", limits, warnings)
	}
	configured := RestoreLimitsFromValues(map[string]any{
		"restore": map[string]any{"max_archive_size": "4KB", "max_expanded_size": "3GB"},
	}, nil)
	if configured.MaxArchiveSize != 4<<10 || configured.MaxExpandedSize != 3<<30 {
		t.Fatalf("configured restore limits = %#v", configured)
	}
}
