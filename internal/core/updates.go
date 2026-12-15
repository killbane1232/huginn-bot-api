package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// LegacyConsumer is reserved for clients using the original auto-ack API.
const LegacyConsumer = "legacy"

var ErrUpdateCursor = errors.New("update cursor conflict")

type UpdateRequest struct {
	Action   string `json:"action"`
	Consumer string `json:"consumer,omitempty"`
	Cursor   *int64 `json:"cursor,omitempty"`
	ID       int64  `json:"update_id,omitempty"`
}

type Update struct {
	Cursor int64            `json:"cursor"`
	ID     int64            `json:"update_id,omitempty"`
	Event  json.RawMessage  `json:"event"`
	Status *TransportStatus `json:"status,omitempty"`
}

// TransportStatus is a local snapshot, independent of all event subscriptions.
type TransportStatus struct {
	Connected     bool   `json:"connected"`
	QueueDepth    int64  `json:"queue_depth"`
	LastPollAgeMS *int64 `json:"last_poll_age_ms"`
}

// PollUpdate never consumes the event. Waiting in Go between nonblocking
// native calls makes an HTTP disconnect cancel the wait immediately.
func PollUpdate(ctx context.Context, client Client, consumer string, cursor *int64, timeout time.Duration) (Update, error) {
	req := UpdateRequest{Action: "poll", Consumer: consumer, Cursor: cursor}
	end := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return Update{}, err
		}
		update, err := client.BotUpdate(req)
		remaining := time.Until(end)
		if err != nil || update.ID > 0 || remaining <= 0 {
			return update, err
		}
		select {
		case <-ctx.Done():
			return Update{}, ctx.Err()
		case <-time.After(min(100*time.Millisecond, remaining)):
		}
	}
}
