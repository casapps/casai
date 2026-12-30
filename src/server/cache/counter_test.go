package cache

import (
	"context"
	"testing"
	"time"
)

func TestMemoryCounterIncrementsAtomically(t *testing.T) {
	store := NewMemory("test:", 100, time.Minute)
	first, err := store.Increment(context.Background(), "request", time.Minute)
	if err != nil || first != 1 {
		t.Fatalf("first increment = %d, %v", first, err)
	}
	second, err := store.Increment(context.Background(), "request", time.Minute)
	if err != nil || second != 2 {
		t.Fatalf("second increment = %d, %v", second, err)
	}
	value, err := store.Get(context.Background(), "request")
	if err != nil || string(value) != "2" {
		t.Fatalf("cached counter = %q, %v", value, err)
	}
}
