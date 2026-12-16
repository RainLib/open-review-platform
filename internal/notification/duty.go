package notification

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/RainLib/open-review-platform/internal/domain"
	"github.com/google/uuid"
)

type DutyStore interface {
	TickDuties(context.Context) error
	ClaimDuty(context.Context) (domain.NotificationDelivery, bool, error)
	FinishDuty(context.Context, uuid.UUID, int, int, bool) error
}

type DutyWorker struct {
	Store  DutyStore
	Sender DeliverySender
	AppURL string
}

func (w DutyWorker) DeliverOne(ctx context.Context) (bool, error) {
	item, worked, err := w.Store.ClaimDuty(ctx)
	if err != nil || !worked || item.Event.Duty == nil {
		return worked, err
	}
	if u, e := url.Parse(w.AppURL); e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" {
		item.Event.Duty.URL = strings.TrimRight(u.String(), "/") + item.Event.Duty.URL
	}
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	status, sendErr := w.Sender.Send(sendCtx, item)
	// Keep provider responses and raw errors outside the database and logs.
	return true, w.Store.FinishDuty(ctx, item.ID, item.Attempt, status, sendErr == nil)
}

// Timers run independently of slow delivery channels. Database leases allow
// multiple notifier replicas and recover in-flight work after a restart.
func (w DutyWorker) Run(ctx context.Context) {
	go func() {
		for ctx.Err() == nil {
			if err := w.Store.TickDuties(ctx); err != nil && ctx.Err() == nil {
				slog.Error("assignment timer failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	for ctx.Err() == nil {
		worked, err := w.DeliverOne(ctx)
		if err == nil && worked {
			continue
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("assignment receipt failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
