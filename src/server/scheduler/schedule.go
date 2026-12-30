package scheduler

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var ErrInvalidSchedule = errors.New("invalid schedule")

type Schedule struct {
	every  time.Duration
	fields [5]field
}

type field struct {
	min, max int
	values   map[int]bool
	wildcard bool
}

func ParseSchedule(expression string) (Schedule, error) {
	expression = strings.TrimSpace(expression)
	switch expression {
	case "@hourly":
		expression = "0 * * * *"
	case "@daily":
		expression = "0 0 * * *"
	case "@weekly":
		expression = "0 0 * * 0"
	case "@monthly":
		expression = "0 0 1 * *"
	case "@yearly", "@annually":
		expression = "0 0 1 1 *"
	}
	if strings.HasPrefix(expression, "@every ") {
		d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(expression, "@every ")))
		if err != nil || d < 10*time.Second {
			return Schedule{}, fmt.Errorf("%w: @every requires a duration of at least 10s", ErrInvalidSchedule)
		}
		return Schedule{every: d}, nil
	}
	parts := strings.Fields(expression)
	if len(parts) != 5 {
		return Schedule{}, fmt.Errorf("%w: expected five cron fields", ErrInvalidSchedule)
	}
	limits := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	schedule := Schedule{}
	for index, value := range parts {
		parsed, err := parseField(value, limits[index][0], limits[index][1])
		if err != nil {
			return Schedule{}, fmt.Errorf("%w: field %d: %v", ErrInvalidSchedule, index+1, err)
		}
		if index == 4 && parsed.values[7] {
			parsed.values[0] = true
		}
		schedule.fields[index] = parsed
	}
	return schedule, nil
}

func parseField(text string, minimum, maximum int) (field, error) {
	result := field{min: minimum, max: maximum, values: make(map[int]bool), wildcard: text == "*" || strings.HasPrefix(text, "*/")}
	for _, item := range strings.Split(text, ",") {
		base, stepText, hasStep := strings.Cut(item, "/")
		step := 1
		if hasStep {
			parsed, err := strconv.Atoi(stepText)
			if err != nil || parsed < 1 {
				return field{}, errors.New("step must be positive")
			}
			step = parsed
		}
		start, end := minimum, maximum
		if base != "*" {
			left, right, hasRange := strings.Cut(base, "-")
			first, err := strconv.Atoi(left)
			if err != nil {
				return field{}, errors.New("value is not an integer")
			}
			start, end = first, first
			if hasRange {
				last, err := strconv.Atoi(right)
				if err != nil {
					return field{}, errors.New("range end is not an integer")
				}
				end = last
			} else if hasStep {
				end = maximum
			}
		}
		if start < minimum || end > maximum || start > end {
			return field{}, errors.New("value is outside the allowed range")
		}
		for value := start; value <= end; value += step {
			result.values[value] = true
		}
	}
	return result, nil
}

func (schedule Schedule) Next(after time.Time, location *time.Location) time.Time {
	if location == nil {
		location = time.UTC
	}
	if schedule.every > 0 {
		return after.Add(schedule.every)
	}
	candidate := after.Truncate(time.Minute).Add(time.Minute)
	limit := candidate.AddDate(5, 0, 0)
	previous := candidate.Add(-time.Minute).In(location)
	_, previousOffset := previous.Zone()
	for candidate.Before(limit) {
		local := candidate.In(location)
		if schedule.matches(local) {
			return candidate
		}
		_, offset := local.Zone()
		if offset > previousOffset && schedule.matchesMissingDSTMinute(previous, local) {
			return candidate
		}
		previous = local
		previousOffset = offset
		candidate = candidate.Add(time.Minute)
	}
	return time.Time{}
}

func (schedule Schedule) matchesMissingDSTMinute(previous, next time.Time) bool {
	wall := time.Date(previous.Year(), previous.Month(), previous.Day(), previous.Hour(), previous.Minute()+1, 0, 0, time.UTC)
	end := time.Date(next.Year(), next.Month(), next.Day(), next.Hour(), next.Minute(), 0, 0, time.UTC)
	for wall.Before(end) {
		if schedule.matches(wall) {
			return true
		}
		wall = wall.Add(time.Minute)
	}
	return false
}

func (schedule Schedule) matches(value time.Time) bool {
	parts := [5]int{value.Minute(), value.Hour(), value.Day(), int(value.Month()), int(value.Weekday())}
	for _, index := range []int{0, 1, 3} {
		part := parts[index]
		if !schedule.fields[index].values[part] {
			return false
		}
	}
	dayMatches := schedule.fields[2].values[parts[2]]
	weekdayMatches := schedule.fields[4].values[parts[4]]
	if schedule.fields[2].wildcard || schedule.fields[4].wildcard {
		return dayMatches && weekdayMatches
	}
	return dayMatches || weekdayMatches
}
