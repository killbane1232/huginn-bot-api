package core

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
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

// The same account can change its login, and different accounts can share
// one. Only the signing key in a login:signature identity identifies a bot.
func signingKey(peer string) string {
	i := strings.LastIndexByte(peer, ':')
	if i <= 0 {
		return ""
	}
	key := peer[i+1:]
	if len(key) != base64.StdEncoding.EncodedLen(ed25519.PublicKeySize) {
		return ""
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(key)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return ""
	}
	return key
}

func updateAuthor(event json.RawMessage) string {
	var e struct {
		Type string `json:"type"`
		Data struct {
			AuthorKey string `json:"author_key"`
			SenderID  string `json:"sender_id"`
		} `json:"data"`
	}
	if json.Unmarshal(event, &e) != nil {
		return ""
	}
	switch e.Type {
	case "message", "message_edited":
		return signingKey(e.Data.AuthorKey)
	case "file_ready":
		return signingKey(e.Data.SenderID)
	}
	return ""
}

func botSigningKey(client Client) (string, error) {
	raw, err := client.GetMe()
	if err != nil {
		return "", err
	}
	var me struct {
		PeerKey string `json:"peer_key"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		return "", errors.New("invalid bot identity")
	}
	key := signingKey(me.PeerKey)
	if key == "" {
		return "", errors.New("missing or invalid bot signing key")
	}
	return key, nil
}

// PollUpdate acknowledges only the bot's own events, for this consumer alone.
// A returned event always stays pending until the caller acknowledges it.
func PollUpdate(ctx context.Context, client Client, consumer string, cursor *int64, timeout time.Duration) (Update, error) {
	req := UpdateRequest{Action: "poll", Consumer: consumer, Cursor: cursor}
	end := time.Now().Add(timeout)
	var ownKey string
	// Bound nonblocking polls even if another client keeps sending messages.
	const maxImmediateSkips = 256
	skipped := 0
	for {
		if err := ctx.Err(); err != nil {
			return Update{}, err
		}
		update, err := client.BotUpdate(req)
		if err != nil {
			return Update{}, err
		}
		if update.ID > 0 {
			author := updateAuthor(update.Event)
			if author == "" {
				return update, nil
			}
			if ownKey == "" {
				ownKey, err = botSigningKey(client)
				if err != nil {
					return Update{}, err
				}
			}
			if author != ownKey {
				return update, nil
			}
			if err := ctx.Err(); err != nil {
				return Update{}, err
			}
			ack, err := client.BotUpdate(UpdateRequest{Action: "ack", Consumer: consumer, Cursor: &update.Cursor, ID: update.ID})
			if err != nil {
				return Update{}, err
			}
			if ack.Cursor != update.ID || ack.Cursor <= update.Cursor {
				return Update{}, ErrUpdateCursor
			}
			req.Cursor = &ack.Cursor
			skipped++
			if (timeout <= 0 && skipped >= maxImmediateSkips) || (timeout > 0 && !time.Now().Before(end)) {
				return Update{Cursor: ack.Cursor}, nil
			}
			continue
		}
		remaining := time.Until(end)
		if remaining <= 0 {
			return update, nil
		}
		select {
		case <-ctx.Done():
			return Update{}, ctx.Err()
		case <-time.After(min(100*time.Millisecond, remaining)):
		}
	}
}
