package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

type fakeCore struct {
	edit        *core.EditMessageRequest
	markup      *core.InlineKeyboardMarkup
	reply       *core.ReplyParameters
	messageChat string
	messageText string
	messageTTL  int
	updateWait  time.Duration
	lastUpdate  core.UpdateRequest
	filePath    string
	retriedID   string
	deletedID   string
	err         error
}

func TestInlineKeyboardRequests(t *testing.T) {
	for _, test := range []struct {
		markup string
		status int
	}{
		{`{"inline_keyboard":[[{"text":"Карта","callback_data":"map:2:9"}],[{"text":"Назад","callback_data":"back"}]]}`, http.StatusOK},
		{`{"inline_keyboard":[[{"text":"x","callback_data":"` + strings.Repeat("я", 32) + `"}]]}`, http.StatusOK},
		{`{"inline_keyboard":[[{"text":"x","callback_data":"` + strings.Repeat("я", 33) + `"}]]}`, http.StatusBadRequest},
		{`{"inline_keyboard":[[{"text":"x","callback_data":""}]]}`, http.StatusBadRequest},
		{`{"inline_keyboard":[[{"text":"","callback_data":"x"}]]}`, http.StatusBadRequest},
		{`{"inline_keyboard":[[]]}`, http.StatusBadRequest},
		{`{}`, http.StatusBadRequest},
		{`{"inline_keyboard":[[{"text":"x","url":"https://example.com"}]]}`, http.StatusBadRequest},
		{`{"inline_keyboard":[[{"text":"x","callback_data":"a","subkey":"b"}]]}`, http.StatusBadRequest},
	} {
		for _, withFile := range []bool{false, true} {
			client := &fakeCore{}
			var request *http.Request
			if withFile {
				var body bytes.Buffer
				writer := multipart.NewWriter(&body)
				_ = writer.WriteField("chat_id", "peer:signature")
				_ = writer.WriteField("caption", "Choose")
				_ = writer.WriteField("reply_markup", test.markup)
				file, err := writer.CreateFormFile("file", "map.txt")
				if err != nil {
					t.Fatal(err)
				}
				_, _ = file.Write([]byte("map"))
				_ = writer.Close()
				request = httptest.NewRequest(http.MethodPost, "/api/v1/files", &body)
				request.Header.Set("Content-Type", writer.FormDataContentType())
			} else {
				request = httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{"chat_id":"peer:signature","text":"Choose","reply_markup":`+test.markup+`}`))
			}
			response := httptest.NewRecorder()
			newTestServer(t, client).ServeHTTP(response, authorized(request))
			if response.Code != test.status {
				t.Fatalf("file=%v: status=%d, want=%d, body=%s", withFile, response.Code, test.status, response.Body.String())
			}
			if test.status == http.StatusOK {
				if client.markup == nil || client.messageChat != "peer:signature" || client.messageText != "Choose" {
					t.Fatal("markup not passed to native core")
				}
				if withFile && client.filePath == "" {
					t.Fatal("attachment not passed to native core")
				}
			} else if client.markup != nil || client.filePath != "" {
				t.Fatal("invalid keyboard reached native core")
			}
		}
	}
}

func (f *fakeCore) Close() error { return nil }
func (f *fakeCore) GetMe() (json.RawMessage, error) {
	return json.RawMessage(`{"id":"bot-id","username":"test-bot"}`), f.err
}
func (f *fakeCore) GetPeers(string) (json.RawMessage, error) {
	return json.RawMessage(`[]`), f.err
}
func (f *fakeCore) GetMessages(string, int, int) (json.RawMessage, error) {
	return json.RawMessage(`[]`), f.err
}
func (f *fakeCore) GetHistoryPage(string, int, string) (json.RawMessage, error) {
	return json.RawMessage(`{"messages":[]}`), f.err
}
func (f *fakeCore) SendMessage(chatID, text string, ttl int) (json.RawMessage, error) {
	f.messageChat, f.messageText, f.messageTTL = chatID, text, ttl
	return json.RawMessage(`{"status":"ok","message_id":"m1"}`), f.err
}
func (f *fakeCore) SendFile(_, _, path string, _ int) (json.RawMessage, error) {
	f.filePath = path
	return json.RawMessage(`{"status":"ok"}`), f.err
}
func (f *fakeCore) RetryMessage(id string) (json.RawMessage, error) {
	f.retriedID = id
	return json.RawMessage(`{"status":"ok","message":{"msg_id":"m1","text":"retried"}}`), f.err
}
func (f *fakeCore) DeleteFailedMessage(id string) (json.RawMessage, error) {
	f.deletedID = id
	return json.RawMessage(`{"status":"ok"}`), f.err
}
func (f *fakeCore) GetUpdate(timeout time.Duration) (json.RawMessage, error) {
	f.updateWait = timeout
	return json.RawMessage(`{"type":"message","data":{"id":"m1"}}`), f.err
}
func (f *fakeCore) BotUpdate(req core.UpdateRequest) (core.Update, error) {
	f.lastUpdate = req
	if req.Action == "poll" {
		data, err := f.GetUpdate(0)
		return core.Update{ID: 1, Event: data}, err
	}
	return core.Update{Cursor: req.ID}, f.err
}
func (f *fakeCore) GetGroups() (json.RawMessage, error) {
	return json.RawMessage(`[]`), f.err
}
func (f *fakeCore) CreateGroup(string) (json.RawMessage, error) {
	return json.RawMessage(`{"uid":"g1"}`), f.err
}
func (f *fakeCore) InviteToGroup(string, string) (json.RawMessage, error) {
	return json.RawMessage(`{"status":"ok"}`), f.err
}
func (f *fakeCore) MarkRead(string) (json.RawMessage, error) {
	return json.RawMessage(`{"status":"ok"}`), f.err
}

func newTestServer(t *testing.T, client core.Client) http.Handler {
	t.Helper()
	server, err := New(client, "secret-token", t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	return server
}

func authorized(request *http.Request) *http.Request {
	request.Header.Set("Authorization", "Bearer secret-token")
	return request
}

func TestRequiresBearerToken(t *testing.T) {
	response := httptest.NewRecorder()
	newTestServer(t, &fakeCore{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestSendMessage(t *testing.T) {
	client := &fakeCore{}
	response := httptest.NewRecorder()
	request := authorized(httptest.NewRequest(http.MethodPost, "/api/v1/messages", bytes.NewBufferString(`{"chat_id":"peer:signature","text":"hello","ttl_seconds":120}`)))
	request.Header.Set("Content-Type", "application/json")
	newTestServer(t, client).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if client.messageChat != "peer:signature" || client.messageText != "hello" || client.messageTTL != 120 {
		t.Fatalf("unexpected native call: %#v", client)
	}
}

func TestRejectsUnknownJSONFields(t *testing.T) {
	response := httptest.NewRecorder()
	request := authorized(httptest.NewRequest(http.MethodPost, "/api/v1/messages", bytes.NewBufferString(`{"chat_id":"peer","text":"hello","unknown":true}`)))
	newTestServer(t, &fakeCore{}).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestFailedMessageActions(t *testing.T) {
	for _, test := range []struct {
		name, method, path, body string
		authorized               bool
		coreError                error
		status                   int
		called                   bool
	}{
		{"retry", http.MethodPost, "/api/v1/messages/retry", `{"message_id":"m1"}`, true, nil, http.StatusOK, true},
		{"delete", http.MethodDelete, "/api/v1/messages/failed/m1", "", true, nil, http.StatusOK, true},
		{"retry unauthorized", http.MethodPost, "/api/v1/messages/retry", `{"message_id":"m1"}`, false, nil, http.StatusUnauthorized, false},
		{"delete unauthorized", http.MethodDelete, "/api/v1/messages/failed/m1", "", false, nil, http.StatusUnauthorized, false},
		{"missing ID", http.MethodPost, "/api/v1/messages/retry", `{}`, true, nil, http.StatusBadRequest, false},
		{"blank ID", http.MethodPost, "/api/v1/messages/retry", `{"message_id":" "}`, true, nil, http.StatusBadRequest, false},
		{"unknown field", http.MethodPost, "/api/v1/messages/retry", `{"message_id":"m1","ttl_seconds":10}`, true, nil, http.StatusBadRequest, false},
		{"multiple objects", http.MethodPost, "/api/v1/messages/retry", `{"message_id":"m1"}{}`, true, nil, http.StatusBadRequest, false},
		{"retry failure", http.MethodPost, "/api/v1/messages/retry", `{"message_id":"m1"}`, true, errors.New("recipient not found"), http.StatusBadGateway, true},
		{"delete failure", http.MethodDelete, "/api/v1/messages/failed/m1", "", true, errors.New("failed message no longer exists"), http.StatusBadGateway, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeCore{err: test.coreError}
			request := httptest.NewRequest(test.method, test.path, bytes.NewBufferString(test.body))
			if test.authorized {
				authorized(request)
			}
			response := httptest.NewRecorder()
			newTestServer(t, client).ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
			id := client.retriedID
			if test.method == http.MethodDelete {
				id = client.deletedID
			}
			if (test.called && id != "m1") || (!test.called && id != "") {
				t.Fatalf("unexpected native call, message ID = %q", id)
			}
			if test.status == http.StatusOK && test.method == http.MethodPost {
				var result struct {
					Message struct {
						ID string `json:"msg_id"`
					} `json:"message"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || result.Message.ID != "m1" {
					t.Fatal("retry response lost the updated message")
				}
			}
		})
	}
}

func TestLongPollingWrapsEvent(t *testing.T) {
	client := &fakeCore{}
	response := httptest.NewRecorder()
	request := authorized(httptest.NewRequest(http.MethodGet, "/api/v1/updates?timeout=7", nil))
	newTestServer(t, client).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if client.lastUpdate.Action != "ack" || client.lastUpdate.ID != 1 || client.lastUpdate.Consumer != core.LegacyConsumer {
		t.Fatal("legacy event was not acknowledged")
	}
	if got := response.Body.String(); got != "{\"event\":{\"type\":\"message\",\"data\":{\"id\":\"m1\"}}}\n" {
		t.Fatalf("body = %s", got)
	}
}

func TestNativeErrorBecomesBadGateway(t *testing.T) {
	client := &fakeCore{err: errors.New("delivery failed")}
	response := httptest.NewRecorder()
	request := authorized(httptest.NewRequest(http.MethodGet, "/api/v1/me", nil))
	newTestServer(t, client).ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadGateway)
	}
}

func TestFileUploadUsesPrivatePersistentFile(t *testing.T) {
	client := &fakeCore{}
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	if err := writer.WriteField("chat_id", "peer"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "picture.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("image-data")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	response := httptest.NewRecorder()
	request := authorized(httptest.NewRequest(http.MethodPost, "/api/v1/files", body))
	request.Header.Set("Content-Type", writer.FormDataContentType())
	newTestServer(t, client).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if filepath.Ext(client.filePath) != ".png" {
		t.Fatalf("stored path = %q", client.filePath)
	}
	info, err := os.Stat(client.filePath)
	if err != nil {
		t.Fatal(err)
	}
	// A private process umask may additionally remove group read.
	if perm := info.Mode().Perm(); perm != 0o640 && perm != 0o600 {
		t.Fatalf("permissions = %o, want 640 or 600", perm)
	}
}

func (f *fakeCore) SendWithMarkup(chatID, text string, files []string, ttl int, markup *core.InlineKeyboardMarkup) (json.RawMessage, error) {
	return f.SendWithOptions(chatID, text, files, ttl, core.MessageOptions{ReplyMarkup: markup})
}

func (f *fakeCore) SendWithOptions(chatID, text string, files []string, ttl int, options core.MessageOptions) (json.RawMessage, error) {
	f.markup = options.ReplyMarkup
	f.reply = options.ReplyParameters
	if len(files) > 0 {
		f.filePath = files[0]
	}
	return f.SendMessage(chatID, text, ttl)
}

func (f *fakeCore) EditMessage(req core.EditMessageRequest) (json.RawMessage, error) {
	f.edit = &req
	return json.RawMessage(`{"status":"ok","message_id":"m1","message":{"msg_id":"m1","revision":1}}`), f.err
}
