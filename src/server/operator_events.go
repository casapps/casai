package server

import (
	"math"
	"sync"
	"time"
)

type operatorEventState struct {
	failures int
	since    time.Time
	lastSent time.Time
	active   bool
}

type operatorEventTracker struct {
	mu     sync.Mutex
	states map[string]operatorEventState
}

func diskLowThreshold(values map[string]any) float64 {
	threshold := integerValueAtPath(values, "notify.disk_low.threshold", 85)
	if threshold == 0 {
		return 0
	}
	if threshold < 0 || threshold > 100 {
		return 85
	}
	return float64(threshold)
}

func (tracker *operatorEventTracker) failure(key string, now time.Time, threshold int, repeat time.Duration, immediate bool) (bool, time.Time) {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if tracker.states == nil {
		tracker.states = make(map[string]operatorEventState)
	}
	state := tracker.states[key]
	if !state.active {
		state.since = now
	}
	state.active = true
	state.failures++
	shouldSend := immediate || state.failures >= threshold
	if shouldSend && (state.lastSent.IsZero() || now.Sub(state.lastSent) >= repeat) {
		tracker.states[key] = state
		return true, state.since
	}
	tracker.states[key] = state
	return false, state.since
}

func (tracker *operatorEventTracker) sent(key string, now time.Time) {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	state := tracker.states[key]
	state.lastSent = now
	tracker.states[key] = state
}

func (tracker *operatorEventTracker) recovered(key string) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	state := tracker.states[key]
	wasActive := state.active
	delete(tracker.states, key)
	return wasActive
}

func (tracker *operatorEventTracker) diskCrossed(key string, usedPercent, threshold float64, now time.Time, repeat time.Duration) (bool, bool) {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if tracker.states == nil {
		tracker.states = make(map[string]operatorEventState)
	}
	state := tracker.states[key]
	if state.active && usedPercent <= threshold-5 {
		delete(tracker.states, key)
		return false, true
	}
	if usedPercent < threshold {
		return false, false
	}
	if !state.active {
		state.since = now
		state.active = true
	}
	if state.lastSent.IsZero() || now.Sub(state.lastSent) >= repeat {
		tracker.states[key] = state
		return true, false
	}
	tracker.states[key] = state
	return false, false
}

func diskUsedPercent(total, free uint64) float64 {
	if total == 0 || free >= total {
		return 0
	}
	return math.Round((float64(total-free)/float64(total))*10000) / 100
}
