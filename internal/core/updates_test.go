package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

type updateFeed struct {
	Client
	events        []json.RawMessage
	cursor        int64
	meErr, ackErr error
	onPoll        func()
}

var botSignature = base64.StdEncoding.EncodeToString(make([]byte, 32))

func (f *updateFeed) GetMe() (json.RawMessage, error) {
	return json.RawMessage(`{"username":"bot","peer_key":"bot:` + botSignature + `"}`), f.meErr
}

func (f *updateFeed) BotUpdate(req UpdateRequest) (Update, error) {
	if req.Consumer != "reader" || (req.Cursor != nil && *req.Cursor != f.cursor) {
		return Update{}, ErrUpdateCursor
	}
	switch req.Action {
	case "poll":
		if f.onPoll != nil {
			f.onPoll()
		}
		if f.cursor < int64(len(f.events)) {
			return Update{Cursor: f.cursor, ID: f.cursor + 1, Event: f.events[f.cursor]}, nil
		}
	case "ack":
		if f.ackErr != nil {
			return Update{}, f.ackErr
		}
		if req.ID != f.cursor+1 {
			return Update{}, ErrUpdateCursor
		}
		f.cursor = req.ID
	default:
		return Update{}, errors.New("unexpected update action")
	}
	return Update{Cursor: f.cursor}, nil
}

func TestPollSkipsOnlyOwnEvents(t *testing.T) {
	other := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	for name, incoming := range map[string]string{
		"namesake":    `{"type":"message","data":{"from":"bot","author_key":"bot:` + other + `","chat_id":"group"}}`,
		"callback":    `{"type":"message","data":{"author_key":"user:` + other + `","text":"","callback_query":{"id":"press"},"reply_parameters":{"message_id":"own"}}}`,
		"edit":        `{"type":"message_edited","data":{"author_key":"user:` + other + `"}}`,
		"file":        `{"type":"file_ready","data":{"sender_id":"user:` + other + `"}}`,
		"missing key": `{"type":"message","data":{"from":"bot"}}`,
		"legacy file": `{"type":"file_ready","data":{"sender_id":"bot"}}`,
		"peers":       `{"type":"peers","data":[]}`,
		"connection":  `{"type":"muninn_connection","data":{"state":"connected"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &updateFeed{events: []json.RawMessage{
				json.RawMessage(`{"type":"message","data":{"author_key":"bot:` + botSignature + `","chat_id":"group"}}`),
				json.RawMessage(`{"type":"message_edited","data":{"author_key":"old:` + botSignature + `"}}`),
				json.RawMessage(`{"type":"file_ready","data":{"sender_id":"bot:` + botSignature + `"}}`),
				json.RawMessage(incoming),
			}}
			for _, cursor := range []int64{0, 3} {
				u, err := PollUpdate(t.Context(), f, "reader", &cursor, 0)
				if err != nil || u.ID != 4 || u.Cursor != 3 || f.cursor != 3 || string(u.Event) != incoming {
					t.Fatalf("unexpected delivery or acknowledgement, id=%d cursor=%d err=%v", u.ID, f.cursor, err)
				}
			}
		})
	}
}

func TestPollOwnMessageOnly(t *testing.T) {
	own := json.RawMessage(`{"type":"message","data":{"author_key":"bot:` + botSignature + `"}}`)
	f := &updateFeed{events: []json.RawMessage{own}}
	wrong := int64(1)
	if _, err := PollUpdate(t.Context(), f, "reader", &wrong, 0); !errors.Is(err, ErrUpdateCursor) {
		t.Fatal("ignored stale cursor")
	}
	f.meErr = errors.New("identity unavailable")
	if _, err := PollUpdate(t.Context(), f, "reader", nil, 0); err == nil || f.cursor != 0 {
		t.Fatal("delivered or confirmed an event without a local identity")
	}
	f.meErr = nil
	f.ackErr = errors.New("ack failed")
	if _, err := PollUpdate(t.Context(), f, "reader", nil, 0); !errors.Is(err, f.ackErr) || f.cursor != 0 {
		t.Fatal("lost acknowledgement failure")
	}
	f.ackErr = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.onPoll = cancel
	if _, err := PollUpdate(ctx, f, "reader", nil, time.Second); !errors.Is(err, context.Canceled) || f.cursor != 0 {
		t.Fatal("advanced cursor after cancellation")
	}
	f.onPoll = nil
	u, err := PollUpdate(t.Context(), f, "reader", nil, 0)
	if err != nil || u.ID != 0 || u.Cursor != 1 || f.cursor != 1 {
		t.Fatal("expected an empty feed with an advanced cursor")
	}
}

func TestPollOwnBacklog(t *testing.T) {
	own := json.RawMessage(`{"type":"message","data":{"author_key":"bot:` + botSignature + `"}}`)
	f := &updateFeed{events: make([]json.RawMessage, 258)}
	for i := range f.events {
		f.events[i] = own
	}
	f.events[257] = json.RawMessage(`{"type":"peers","data":[]}`)
	first, err := PollUpdate(t.Context(), f, "reader", nil, 0)
	if err != nil || first.ID != 0 || first.Cursor != 256 {
		t.Fatal("nonblocking poll did not bound the backlog")
	}
	next, err := PollUpdate(t.Context(), f, "reader", &first.Cursor, 0)
	if err != nil || next.ID != 258 || next.Cursor != 257 || f.cursor != 257 {
		t.Fatal("could not resume after a burst of outgoing messages")
	}

	synctest.Test(t, func(t *testing.T) {
		f := &updateFeed{events: []json.RawMessage{own, own, own}}
		f.onPoll = func() { time.Sleep(50 * time.Millisecond) }
		u, err := PollUpdate(t.Context(), f, "reader", nil, 100*time.Millisecond)
		if err != nil || u.ID != 0 || u.Cursor != 2 || f.cursor != 2 {
			t.Fatal("skipping outgoing messages reset the original long poll deadline")
		}
	})
}
