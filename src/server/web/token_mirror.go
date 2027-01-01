package web

import (
	"context"
	"errors"
	"time"

	"github.com/casapps/casai/src/server/instances"
)

// TokenMirrorBroker is the private broker channel used by the web child.
type TokenMirrorBroker interface {
	MirrorNext(context.Context, uint64) (*instances.TokenMirrorEvent, error)
	MirrorAck(context.Context, uint64) error
}

// TokenMirrorStore persists an event and its contiguous cursor in one transaction.
type TokenMirrorStore interface {
	AppliedTokenMirrorSequence(context.Context) (uint64, error)
	ApplyTokenMirrorEvent(context.Context, instances.TokenMirrorEvent) error
}

// TokenMirror synchronizes durable broker metadata with the web database.
type TokenMirror struct {
	Broker     TokenMirrorBroker
	Store      TokenMirrorStore
	Poll       time.Duration
	MinBackoff time.Duration
	MaxBackoff time.Duration
}

// SyncOnce acknowledges the database cursor before fetching one next event.
func (mirror *TokenMirror) SyncOnce(ctx context.Context) (bool, error) {
	if ctx == nil || mirror == nil || mirror.Broker == nil || mirror.Store == nil {
		return false, errors.New("token mirror dependencies are required")
	}
	cursor, err := mirror.Store.AppliedTokenMirrorSequence(ctx)
	if err != nil {
		return false, err
	}
	if err := mirror.Broker.MirrorAck(ctx, cursor); err != nil {
		return false, err
	}
	event, err := mirror.Broker.MirrorNext(ctx, cursor)
	if err != nil {
		return false, err
	}
	if event == nil {
		return false, nil
	}
	if event.Sequence != cursor+1 || event.Username == "" || event.UID == "" || event.Generation == 0 || event.CreatedAt <= 0 || event.LastSeenAt != nil && *event.LastSeenAt < 0 || event.Scope != "web" && event.Scope != "agent" || event.Scope == "web" && event.Name != "" || event.Scope == "agent" && event.Name == "" {
		return false, errors.New("broker returned an invalid token mirror event")
	}
	if err := mirror.Store.ApplyTokenMirrorEvent(ctx, *event); err != nil {
		return false, err
	}
	if err := mirror.Broker.MirrorAck(ctx, event.Sequence); err != nil {
		return false, err
	}
	return true, nil
}

// Run polls continuously and backs off after database or broker failures.
func (mirror *TokenMirror) Run(ctx context.Context) error {
	if ctx == nil || mirror == nil {
		return errors.New("token mirror is required")
	}
	minimum := mirror.MinBackoff
	if minimum <= 0 {
		minimum = time.Second
	}
	maximum := mirror.MaxBackoff
	if maximum < minimum {
		maximum = 30 * time.Second
	}
	poll := mirror.Poll
	if poll <= 0 {
		poll = time.Second
	}
	backoff := minimum
	for {
		applied, err := mirror.SyncOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		wait := poll
		if err != nil {
			wait = backoff
			backoff *= 2
			if backoff > maximum {
				backoff = maximum
			}
		} else {
			backoff = minimum
			if applied {
				wait = 0
			}
		}
		if wait <= 0 {
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
