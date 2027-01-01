package scheduler

import (
	"errors"
	"testing"
	"time"
)

func TestParseScheduleAndNext(t *testing.T) {
	schedule, err := ParseSchedule("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.January, 2, 2, 30, 0, 0, location)
	want := time.Date(2026, time.January, 3, 2, 30, 0, 0, location)
	if got := schedule.Next(start, location); !got.Equal(want) {
		t.Fatalf("Next() = %s, want %s", got, want)
	}
}

func TestEveryScheduleAndBounds(t *testing.T) {
	schedule, err := ParseSchedule("@every 15m")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	if got, want := schedule.Next(start, time.UTC), start.Add(15*time.Minute); !got.Equal(want) {
		t.Fatalf("Next() = %s, want %s", got, want)
	}
	if _, err := ParseSchedule("@every 5s"); !errors.Is(err, ErrInvalidSchedule) {
		t.Fatalf("ParseSchedule() error = %v, want ErrInvalidSchedule", err)
	}
	for _, expression := range []string{"@every 0s", "@every -1s", "@every 999999999999999999h"} {
		if _, err := ParseSchedule(expression); !errors.Is(err, ErrInvalidSchedule) {
			t.Errorf("ParseSchedule(%q) error = %v, want ErrInvalidSchedule", expression, err)
		}
	}
}

func TestDefaultTimeoutUsesConfiguredScheduleGap(t *testing.T) {
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		expression string
		want       time.Duration
	}{
		{expression: "@every 2m", want: time.Minute},
		{expression: "@every 10s", want: 10 * time.Second},
		{expression: "* * * * *", want: 30 * time.Second},
		{expression: "0 2 * * *", want: time.Hour},
	} {
		schedule, err := ParseSchedule(test.expression)
		if err != nil {
			t.Fatalf("ParseSchedule(%q): %v", test.expression, err)
		}
		if got := DefaultTimeoutForSchedule(schedule, time.UTC, now); got != test.want {
			t.Errorf("DefaultTimeoutForSchedule(%q) = %s, want %s", test.expression, got, test.want)
		}
	}
}

func TestCronRejectsInvalidFields(t *testing.T) {
	for _, expression := range []string{"", "60 * * * *", "0 24 * * *", "*/0 * * * *", "0 0 32 * *", "0 0 * 13 *", "0 0 * * 8"} {
		if _, err := ParseSchedule(expression); !errors.Is(err, ErrInvalidSchedule) {
			t.Errorf("ParseSchedule(%q) error = %v, want ErrInvalidSchedule", expression, err)
		}
	}
}

func TestRandomizedSchedulesStayInsideWindow(t *testing.T) {
	for _, id := range []string{"geoip_update", "blocklist_update", "cve_update", "update_check"} {
		expression, err := RandomizedSchedule(id)
		if err != nil {
			t.Fatal(err)
		}
		schedule, err := ParseSchedule(expression)
		if err != nil {
			t.Fatalf("ParseSchedule(%q): %v", expression, err)
		}
		for hour := range schedule.fields[1].values {
			if hour < 3 || hour > 5 {
				t.Fatalf("randomized schedule %q is outside 03:00-05:59", expression)
			}
		}
		if id == "geoip_update" && !schedule.fields[4].values[0] {
			t.Fatalf("GeoIP schedule %q is not weekly on Sunday", expression)
		}
	}
}

func TestCronRunsAtFirstValidInstantAfterDSTGap(t *testing.T) {
	schedule, err := ParseSchedule("30 2 * * *")
	if err != nil {
		t.Fatal(err)
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.March, 7, 2, 30, 0, 0, location)
	got := schedule.Next(start, location).In(location)
	if want := time.Date(2026, time.March, 8, 3, 0, 0, 0, location); !got.Equal(want) {
		t.Fatalf("DST gap next run = %s, want %s", got, want)
	}
}

func TestCronUsesFirstOccurrenceDuringDSTOverlap(t *testing.T) {
	schedule, err := ParseSchedule("30 1 * * *")
	if err != nil {
		t.Fatal(err)
	}
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, location)
	got := schedule.Next(start, location).In(location)
	_, offset := got.Zone()
	if got.Hour() != 1 || got.Minute() != 30 || offset != -4*60*60 {
		t.Fatalf("DST overlap next run = %s, offset %d; want first 01:30 occurrence", got, offset)
	}
}
