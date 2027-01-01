package server

import (
	"testing"
	"time"
)

func TestDiskLowThresholdZeroDisablesAndInvalidValuesDefault(t *testing.T) {
	for _, test := range []struct {
		name  string
		value int
		want  float64
	}{
		{name: "disabled", value: 0, want: 0},
		{name: "configured", value: 91, want: 91},
		{name: "negative defaults", value: -1, want: 85},
		{name: "too high defaults", value: 101, want: 85},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := map[string]any{"notify": map[string]any{"disk_low": map[string]any{"threshold": test.value}}}
			if got := diskLowThreshold(values); got != test.want {
				t.Fatalf("diskLowThreshold() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestDatabaseNotificationThresholdRepeatAndRecovery(t *testing.T) {
	var tracker operatorEventTracker
	start := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	for attempt := 1; attempt < 3; attempt++ {
		if send, _ := tracker.failure("database", start.Add(time.Duration(attempt)*time.Minute), 3, 24*time.Hour, false); send {
			t.Fatalf("failure %d notified before the threshold", attempt)
		}
	}
	if send, since := tracker.failure("database", start.Add(3*time.Minute), 3, 24*time.Hour, false); !send || !since.Equal(start.Add(time.Minute)) {
		t.Fatalf("threshold result = (%t, %s)", send, since)
	}
	tracker.sent("database", start.Add(3*time.Minute))
	if send, _ := tracker.failure("database", start.Add(4*time.Minute), 3, 24*time.Hour, false); send {
		t.Fatal("repeat fired before its interval")
	}
	if send, _ := tracker.failure("database", start.Add(24*time.Hour+3*time.Minute), 3, 24*time.Hour, false); !send {
		t.Fatal("repeat did not fire at its interval")
	}
	if !tracker.recovered("database") || tracker.recovered("database") {
		t.Fatal("recovery did not clear the active event exactly once")
	}
}

func TestDiskNotificationThresholdRecoveryAndRepeat(t *testing.T) {
	var tracker operatorEventTracker
	start := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if send, recovered := tracker.diskCrossed("volume-a", 84.9, 85, start, 24*time.Hour); send || recovered {
		t.Fatal("disk notified below threshold")
	}
	if send, recovered := tracker.diskCrossed("volume-a", 85, 85, start, 24*time.Hour); !send || recovered {
		t.Fatal("threshold crossing was not reported")
	}
	tracker.sent("volume-a", start)
	if send, _ := tracker.diskCrossed("volume-a", 91, 85, start.Add(time.Hour), 24*time.Hour); send {
		t.Fatal("disk repeat fired too early")
	}
	if send, _ := tracker.diskCrossed("volume-a", 90, 85, start.Add(24*time.Hour), 24*time.Hour); !send {
		t.Fatal("disk repeat did not fire")
	}
	if send, recovered := tracker.diskCrossed("volume-a", 80, 85, start.Add(25*time.Hour), 24*time.Hour); send || !recovered {
		t.Fatal("five-point recovery did not reset the event")
	}
}

func TestDiskUsedPercentAndByteFormatting(t *testing.T) {
	if got := diskUsedPercent(100, 15); got != 85 {
		t.Fatalf("diskUsedPercent() = %v, want 85", got)
	}
	if got := formatDiskBytes(1024*1024, "en"); got != "1 MiB" {
		t.Fatalf("formatDiskBytes() = %q, want 1 MiB", got)
	}
}
