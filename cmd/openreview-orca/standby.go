package main

import (
	"context"
	"errors"
	"github.com/RainLib/open-review-platform/internal/orcafleet"
	"github.com/RainLib/open-review-platform/internal/store"
	"github.com/google/uuid"
	"os"
	"time"
)

func standby(ctx context.Context, c *orcafleet.Client, q *orcafleet.Queue, mount string) error {
	dsn := os.Getenv("CONTROL_DATABASE_URL")
	if dsn == "" {
		return errors.New("bridge standby requires a control database")
	}
	db, e := store.Open(ctx, dsn)
	if e != nil {
		return e
	}
	defer db.Close()
	r := q.Route()
	candidate := store.BridgeLease{Installation: uuid.MustParse(r.Installation), Holder: uuid.New(), Repository: r.Name, Run: r.Run}
	var lease store.BridgeLease
	for {
		lease, e = db.AcquireBridge(ctx, candidate)
		if e == nil {
			break
		}
		if !errors.Is(e, store.ErrConflict) {
			return e
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.ReserveLaunch = func(ctx context.Context, id string) error {
		attempt, err := uuid.Parse(id)
		if err != nil || attempt == uuid.Nil {
			return store.ErrConflict
		}
		return db.BridgePulse(ctx, lease, attempt)
	}
	go func() {
		tick := time.NewTicker(7 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				pulse, stop := context.WithTimeout(ctx, 4*time.Second)
				err := db.BridgePulse(pulse, lease, uuid.Nil)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return c.Serve(ctx, q, mount)
}
