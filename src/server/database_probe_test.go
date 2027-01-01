package server

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunDatabaseChecksGivesEachStoreIndependentTwoSecondDeadline(t *testing.T) {
	var deadlines []time.Duration
	checkWithDeadline := func(ctx context.Context) (bool, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("database probe has no deadline")
		}
		deadlines = append(deadlines, time.Until(deadline))
		return len(deadlines) == 2, nil
	}
	recovered, err := runDatabaseChecks(context.Background(), checkWithDeadline, checkWithDeadline)
	if err != nil || !recovered {
		t.Fatalf("runDatabaseChecks() = (%t, %v), want recovery success", recovered, err)
	}
	if len(deadlines) != 2 {
		t.Fatalf("probe deadlines = %d, want two", len(deadlines))
	}
	for _, remaining := range deadlines {
		if remaining <= 0 || remaining > 2*time.Second {
			t.Fatalf("probe deadline = %s, want <= 2s", remaining)
		}
	}
}

func TestRunDatabaseChecksStopsAfterFirstFailure(t *testing.T) {
	wantErr := errors.New("probe failed")
	called := false
	_, err := runDatabaseChecks(context.Background(), func(context.Context) (bool, error) {
		return false, wantErr
	}, func(context.Context) (bool, error) {
		called = true
		return false, nil
	})
	if !errors.Is(err, wantErr) || called {
		t.Fatalf("runDatabaseChecks() err = %v, later check called = %t", err, called)
	}
}
