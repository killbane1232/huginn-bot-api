package api

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

func TestEditValidationAndConflict(t *testing.T) {
	for _, tt := range []struct {
		body, nativeError string
		status            int
	}{
		{`{"text":"new","expected_revision":0}`, "", 200},
		{`{"text":"new","expected_revision":0,"expected_revision_id":""}`, "", 200},
		{`{"text":"new"}`, "", 200},
		{`{"text":"x","expected_revision_id":"wrong"}`, "", 400},
		{`{"text":"x","expected_revision":null,"expected_revision_id":"wrong"}`, "", 400},
		{`{"text":"x","expected_revision":1}`, "", 400},
		{`{"reply_markup":null}`, "", 200},
		{`{"reply_markup":{"inline_keyboard":[]}}`, "", 200},
		{`{}`, "", 400},
		{`{"text":"x","message_id":"other"}`, "", 400},
		{`{"text":"x","expected_revision":-1}`, "", 400},
		{`{"reply_markup":{}}`, "", 400},
		{`{"reply_markup":{"inline_keyboard":[[{"text":"x","callback_data":"a","unknown":true}]]}}`, "", 400},
		{`{"text":"new"}`, "message was changed; reload its latest version", 409},
		{`{"text":"new"}`, "message not found", 404},
		{`{"text":"new"}`, "only your own messages can be edited", 403},
	} {
		client := &fakeCore{}
		if tt.nativeError != "" {
			client.err = errors.New(tt.nativeError)
		}
		response := httptest.NewRecorder()
		newTestServer(t, client).ServeHTTP(response, authorized(httptest.NewRequest("PATCH", "/api/v1/messages/m", strings.NewReader(tt.body))))
		if response.Code != tt.status {
			t.Fatalf("%s: %d %s", tt.body, response.Code, response.Body.String())
		}
		if tt.status == 200 && (client.edit == nil || client.edit.MessageID != "m") {
			t.Fatal("edit was not forwarded")
		}
		if tt.status == 400 && client.edit != nil {
			t.Fatal("invalid edit reached core")
		}
	}
}

func TestNativeHTTPEditsSurviveRestart(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("requires rebuilt native library")
	}
	options := offlineOptions(t, library, "edit-bot")
	client, err := core.Open(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	server := newTestServer(t, client)
	call := func(method, path, body string, want int) []byte {
		t.Helper()
		r := httptest.NewRecorder()
		server.ServeHTTP(r, authorized(httptest.NewRequest(method, path, strings.NewReader(body))))
		if r.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, r.Code, r.Body.String())
		}
		return r.Body.Bytes()
	}
	sent := call("POST", "/api/v1/messages", `{"chat_id":"unknown","text":"zero","reply_markup":{"inline_keyboard":[[{"text":"Map","callback_data":"map"}]]}}`, 200)
	var ack struct {
		ID string `json:"message_id"`
	}
	if err := json.Unmarshal(sent, &ack); err != nil || ack.ID == "" {
		t.Fatalf("missing ID: %s", sent)
	}
	path := "/api/v1/messages/" + ack.ID
	call("PATCH", path, `{"text":"wrong","expected_revision_id":"other"}`, 400)
	first := call("PATCH", path, `{"text":"one","expected_revision":0}`, 200)
	var edit struct {
		Message struct {
			Revision   int64  `json:"revision"`
			RevisionID string `json:"revision_id"`
			Text       string `json:"text"`
		} `json:"message"`
	}
	if err := json.Unmarshal(first, &edit); err != nil || edit.Message.Revision != 1 || edit.Message.RevisionID == "" {
		t.Fatalf("invalid edit: %s", first)
	}
	call("PATCH", path, `{"text":"stale","expected_revision":0}`, 409)
	call("PATCH", path, `{"text":"stale","expected_revision":1,"expected_revision_id":"other"}`, 409)
	body, _ := json.Marshal(map[string]any{"text": "two", "reply_markup": nil, "expected_revision": 1, "expected_revision_id": edit.Message.RevisionID})
	status := make(chan int, 2)
	for range 2 {
		go func() {
			r := httptest.NewRecorder()
			server.ServeHTTP(r, authorized(httptest.NewRequest("PATCH", path, strings.NewReader(string(body)))))
			status <- r.Code
		}()
	}
	if a, b := <-status, <-status; !(a == 200 && b == 409 || a == 409 && b == 200) {
		t.Fatalf("concurrent edit statuses %d and %d, want one success and one conflict", a, b)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	client, err = core.Open(options)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.GetMessages("unknown", 64, 0)
	if err != nil {
		t.Fatal(err)
	}
	var history []struct {
		ID       string                     `json:"msg_id"`
		Text     string                     `json:"text"`
		Revision int64                      `json:"revision"`
		Markup   *core.InlineKeyboardMarkup `json:"reply_markup"`
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].ID != ack.ID || history[0].Text != "two" || history[0].Revision != 2 || history[0].Markup != nil {
		t.Fatalf("wrong history after restart: %s", raw)
	}
}
