package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

const updatesPath = "/api/v1/updates"

type pollProbe struct {
	fakeCore
	calls   atomic.Int32
	started chan struct{}
}

func (p *pollProbe) BotUpdate(req core.UpdateRequest) (core.Update, error) {
	if p.calls.Add(1) == 1 && p.started != nil {
		close(p.started)
	}
	if req.Consumer == "second" {
		return core.Update{ID: 1, Event: json.RawMessage(`{"type":"message","data":{}}`)}, nil
	}
	return core.Update{}, nil
}

func TestUpdateValidationHeadAndCancelledGET(t *testing.T) {
	client := &pollProbe{}
	s := openServer(t, client, t.TempDir())
	head := doRequest(t, s, httptest.NewRequest("HEAD", updatesPath, nil), "", 200)
	if head.Body.Len() != 0 {
		t.Fatal("HEAD must not return an event")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("GET", updatesPath, nil).WithContext(ctx)
	s.ServeHTTP(httptest.NewRecorder(), authorized(req))
	for _, q := range []string{"?consumer=", "?consumer=legacy", "?consumer=a&consumer=b", "?consumer=abc%00", "?consumer=%XX", "?consumer=" + strings.Repeat("x", 65), "?cursor=0", "?consumer=a&cursor=-1", "?consumer=a&cursor=1&cursor=2", "?timeout=31", "?timeout=-1"} {
		doRequest(t, s, httptest.NewRequest("GET", updatesPath+q, nil), "", 400)
	}
	for _, body := range []string{`{}`, `{"consumer":"legacy","update_id":1}`, `{"consumer":"a","update_id":0}`, `{"consumer":"a","update_id":-2}`, `{"consumer":"a","update_id":2,"extra":true}`} {
		doRequest(t, s, httptest.NewRequest("POST", updatesPath+"/ack", strings.NewReader(body)), "", 400)
	}
	if client.calls.Load() != 0 {
		t.Fatal("invalid or cancelled request touched the feed")
	}
}

func TestUpdatePollCancellationAndConcurrentReaders(t *testing.T) {
	for _, q := range []string{"", "&consumer=first"} {
		client := &pollProbe{started: make(chan struct{})}
		s := openServer(t, client, t.TempDir())
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		path := updatesPath + "?timeout=30" + q
		r := authorized(httptest.NewRequest("GET", path, nil).WithContext(ctx))
		done := make(chan struct{})
		go func() { s.ServeHTTP(httptest.NewRecorder(), r); close(done) }()
		select {
		case <-client.started:
		case <-time.After(time.Second):
			t.Fatal("poll did not start")
		}
		doRequest(t, s, httptest.NewRequest("GET", path, nil), "", 409)
		doRequest(t, s, httptest.NewRequest("GET", updatesPath+"?consumer=second&timeout=0", nil), "", 200)
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("long poll continued after cancellation")
		}
		w := doRequest(t, s, httptest.NewRequest("GET", updatesPath+"?timeout=0"+q, nil), "", 200)
		if !strings.Contains(w.Body.String(), `"event":null`) {
			t.Fatal("timeout changed the response contract")
		}
	}
}

type disconnectedWriter struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (w disconnectedWriter) FlushError() error {
	if w.onFlush != nil {
		w.onFlush()
		return nil
	}
	return errors.New("client disconnected")
}

// Seed the native journal only while the offline fixture is closed. Use the
// bot's own login with another signing key: a namesake is a real sender.
func seedIncomingUpdates(t *testing.T, opts core.Options, count int) []string {
	t.Helper()
	dsn := url.URL{Scheme: "file", Path: opts.Database, RawQuery: "mode=rw"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var owner string
	if err := tx.QueryRow(`SELECT json_extract(value,'$.sign_public') FROM config_values WHERE name='crypto_keys'`).Scan(&owner); err != nil || owner == "" {
		t.Fatal("missing bot signing key", err)
	}
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	author := opts.Username + ":" + base64.StdEncoding.EncodeToString(public)
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("incoming-%03d", i)
		data, err := json.Marshal(map[string]any{
			"msg_id": ids[i], "from": opts.Username, "author_key": author, "chat_id": author,
			"text": "fixture", "timestamp": time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO bot_updates(owner,kind,data) VALUES(?,'message',?)", owner, data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// The legacy subscription already exists, so acknowledging the named reader
// cannot collect events before we also exercise the compatibility endpoint.
func checkIncomingAfterOwnUpdates(t *testing.T, server *Server, want string) {
	t.Helper()
	var firstID string
	for _, query := range []string{"&consumer=worker", ""} {
		path := updatesPath + "?timeout=0" + query
		var cursor int64
		for attempts := 0; ; attempts++ {
			if attempts > 8 {
				t.Fatalf("%s: reader never reached the incoming event", path)
			}
			poll := path
			if query != "" {
				poll += "&cursor=" + strconv.FormatInt(cursor, 10)
			}
			w := doRequest(t, server, httptest.NewRequest("GET", poll, nil), "", 200)
			var result core.Update
			var event struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			}
			if json.Unmarshal(w.Body.Bytes(), &result) != nil || json.Unmarshal(result.Event, &event) != nil || event.Type == "" {
				t.Fatalf("%s: own events hid the next incoming message", path)
			}
			switch event.Type {
			case "peers", "muninn_connection":
				// Startup and group creation can also produce state snapshots.
			case "message":
				var msg historyMessage
				if json.Unmarshal(event.Data, &msg) != nil || msg.ID != want || msg.SendError != "" {
					t.Fatalf("%s: returned an outgoing message instead of the incoming one", path)
				}
				if query != "" {
					firstID = strconv.FormatInt(result.ID, 10)
					again := doRequest(t, server, httptest.NewRequest("GET", path, nil), "", 200)
					if result.ID == 0 || !bytes.Equal(again.Body.Bytes(), w.Body.Bytes()) {
						t.Fatal("skipping own messages also consumed an incoming event")
					}
				} else if w.Header().Get("X-Huginn-Update-Id") != firstID {
					t.Fatal("legacy and named consumers received different incoming events")
				}
			default:
				t.Fatalf("%s: unexpected event %s", path, event.Type)
			}
			if query != "" {
				body := fmt.Sprintf(`{"consumer":"worker","update_id":%d}`, result.ID)
				doRequest(t, server, httptest.NewRequest("POST", updatesPath+"/ack", strings.NewReader(body)), "", 200)
				cursor = result.ID
			}
			if event.Type == "message" {
				break
			}
		}
	}
}

func TestNativeHTTPDurableUpdates(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("requires rebuilt native library")
	}
	opts := offlineOptions(t, library, "event-bot")
	dir := t.TempDir()
	var client *core.Native
	var server *Server
	open := func() {
		t.Helper()
		c, err := core.Open(opts)
		if err != nil {
			t.Fatal(err)
		}
		client = c
		t.Cleanup(func() { _ = c.Close() })
		server = openServer(t, c, dir)
	}
	stop := func() {
		t.Helper()
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
	}
	open()
	stop()
	const count = 135
	ids := seedIncomingUpdates(t, opts, count)
	open() // No reader existed while the messages arrived.
	poll := func(name string) core.Update {
		t.Helper()
		w := doRequest(t, server, httptest.NewRequest("GET", updatesPath+"?timeout=0&consumer="+name, nil), "", 200)
		var result core.Update
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	ack := func(name string, id int64, status int) {
		t.Helper()
		body := fmt.Sprintf(`{"consumer":%q,"update_id":%d}`, name, id)
		doRequest(t, server, httptest.NewRequest("POST", updatesPath+"/ack", strings.NewReader(body)), "", status)
	}
	first := poll("reader&cursor=0")
	other := poll("slow")
	if first.ID == 0 || first.ID != other.ID {
		t.Fatal("independent readers missed the head of the queue")
	}
	ack("reader", first.ID+1, 409)
	stop()
	open() // The previous response or its acknowledgement may have been lost.
	again := poll("reader&cursor=0")
	if again.ID != first.ID || !bytes.Equal(again.Event, first.Event) {
		t.Fatal("unacknowledged event changed on restart")
	}
	// Failed flush and cancellation after writing both leave legacy delivery
	// unacknowledged. Both requests must see exactly the same event again.
	legacy := updatesPath + "?timeout=0"
	for _, abort := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		w := disconnectedWriter{ResponseRecorder: httptest.NewRecorder()}
		if abort {
			w.onFlush = cancel
		}
		server.ServeHTTP(w, authorized(httptest.NewRequest("GET", legacy, nil).WithContext(ctx)))
		cancel()
		if w.Header().Get("X-Huginn-Update-Id") != strconv.FormatInt(first.ID, 10) {
			t.Fatal("legacy poll advanced on disconnect")
		}
	}
	w := doRequest(t, server, httptest.NewRequest("GET", legacy, nil), "", 200)
	if w.Header().Get("X-Huginn-Update-Id") != strconv.FormatInt(first.ID, 10) {
		t.Fatal("legacy reader lost the event")
	}
	doRequest(t, server, httptest.NewRequest("DELETE", updatesPath+"/consumers/legacy", nil), "", 200)
	var cursor int64
	seen := 0
	for range count + 20 {
		update := poll("reader&cursor=" + strconv.FormatInt(cursor, 10))
		if update.Cursor != cursor {
			t.Fatal("unexpected subscription cursor")
		}
		if update.ID == 0 {
			break
		}
		if update.ID <= cursor {
			t.Fatal("out of order or duplicate update after confirmation")
		}
		var event struct {
			Type string         `json:"type"`
			Data historyMessage `json:"data"`
		}
		if err := json.Unmarshal(update.Event, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "message" {
			if seen >= count || event.Data.ID != ids[seen] || event.Data.SendError != "" {
				t.Fatalf("missing or duplicate event at %d", seen)
			}
			seen++
		}
		ack("reader", update.ID, 200)
		if cursor == 0 {
			ack("reader", update.ID, 200)
			doRequest(t, server, httptest.NewRequest("GET", updatesPath+"?timeout=0&consumer=reader&cursor=0", nil), "", 409)
		}
		cursor = update.ID
	}
	if seen != count || poll("slow").ID != first.ID {
		t.Fatalf("got %d of %d events or slow reader lost its place", seen, count)
	}
	doRequest(t, server, httptest.NewRequest("DELETE", updatesPath+"/consumers/slow", nil), "", 200)
	ack("slow", first.ID, 409)
	if result := poll("new"); result.ID != 0 {
		t.Fatal("acknowledged events were not collected")
	}
}
