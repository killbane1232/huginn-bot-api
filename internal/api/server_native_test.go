package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

type historyMessage struct {
	ID         string    `json:"msg_id"`
	ChatID     string    `json:"chat_id"`
	Text       string    `json:"text"`
	Timestamp  time.Time `json:"timestamp"`
	SendError  string    `json:"send_error"`
	TTLSeconds int       `json:"ttl_seconds"`
	Files      []struct {
		Path        string `json:"file_path"`
		TotalChunks int    `json:"total_chunks"`
	} `json:"files"`
}

func offlineOptions(t *testing.T, library, username string) core.Options {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte("[reticulum]\n  share_instance = No\n  enable_transport = No\n[interfaces]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return core.Options{LibraryPath: library, Username: username, MuninnAddr: "rns://0123456789abcdef0123456789abcdef", RNSConfig: path, Database: filepath.Join(dir, "core.db"), ChunkTTL: "1w"}
}

func TestNativeHTTPFailedMessageLifecycle(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("set HUGINN_CORE_TEST_LIBRARY to a rebuilt core")
	}
	const chatID = "unknown-recipient"
	options := offlineOptions(t, library, "test-bot")
	dir := filepath.Dir(options.Database)
	var client *core.Native
	var server http.Handler
	open := func() {
		t.Helper()
		var err error
		client, err = core.Open(options)
		if err != nil {
			t.Fatal(err)
		}
		server, err = New(client, "secret-token", filepath.Join(dir, "uploads"), slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
	}
	defer func() {
		if client != nil {
			_ = client.Close()
		}
	}()
	open()
	request := func(method, path string, body io.Reader, contentType string, status int) []byte {
		t.Helper()
		r := authorized(httptest.NewRequest(method, path, body))
		r.Header.Set("Content-Type", contentType)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, r)
		if response.Code != status {
			t.Fatalf("%s %s: status = %d, want %d", method, path, response.Code, status)
		}
		return response.Body.Bytes()
	}
	jsonRequest := func(method, path, body string, status int) []byte {
		t.Helper()
		return request(method, path, bytes.NewBufferString(body), "application/json", status)
	}
	history := func(chat string) []historyMessage {
		t.Helper()
		raw := jsonRequest(http.MethodGet, "/api/v1/messages?chat_id="+url.QueryEscape(chat), "", http.StatusOK)
		var messages []historyMessage
		if err := json.Unmarshal(raw, &messages); err != nil {
			t.Fatal(err)
		}
		return messages
	}
	restart := func() {
		t.Helper()
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
		open()
	}
	// The first event confirms that the bridge subscribed before the send.
	if event, err := client.GetUpdate(time.Second); err != nil || len(event) == 0 {
		t.Fatal("core event loop did not start")
	}
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	for name, value := range map[string]string{"chat_id": chatID, "caption": "saved attachment", "ttl_seconds": "1234"} {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("file", "attachment.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "attachment contents"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	raw := request(http.MethodPost, "/api/v1/files", body, writer.FormDataContentType(), http.StatusOK)
	var accepted struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &accepted); err != nil || accepted.Status != "ok" {
		t.Fatal("unknown recipient was not accepted locally")
	}
	messages := history(chatID)
	if len(messages) != 1 {
		t.Fatal("accepted upload is missing from history")
	}
	failed := messages[0]
	if failed.ID == "" || failed.ChatID != chatID || failed.Text != "saved attachment" || failed.SendError != "recipient not found" || failed.TTLSeconds != 1234 || len(failed.Files) != 1 || failed.Files[0].TotalChunks != 0 {
		t.Fatal("saved failure lost message fields or prematurely queued its attachment")
	}
	gotEvent := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		raw := jsonRequest(http.MethodGet, "/api/v1/updates?timeout=1", "", http.StatusOK)
		var update struct {
			Event struct {
				Type string         `json:"type"`
				Data historyMessage `json:"data"`
			} `json:"event"`
		}
		if err := json.Unmarshal(raw, &update); err == nil && update.Event.Type == "message" && update.Event.Data.ID == failed.ID {
			if update.Event.Data.SendError != failed.SendError {
				t.Fatal("message event lost send_error")
			}
			gotEvent = true
			break
		}
	}
	if !gotEvent {
		t.Fatal("saved failure did not produce a message event")
	}
	restart()
	messages = history(chatID)
	if len(messages) != 1 || messages[0].ID != failed.ID || messages[0].SendError != failed.SendError || messages[0].TTLSeconds != 1234 {
		t.Fatal("failure did not survive restart")
	}
	path := failed.Files[0].Path
	if data, err := os.ReadFile(path); err != nil || string(data) != "attachment contents" {
		t.Fatal("accepted upload was not retained for manual retry")
	}
	retryBody := `{"message_id":"` + failed.ID + `"}`
	jsonRequest(http.MethodPost, "/api/v1/messages/retry", retryBody, http.StatusBadGateway)
	messages = history(chatID)
	if len(messages) != 1 || messages[0].ID != failed.ID || messages[0].SendError != failed.SendError {
		t.Fatal("unsuccessful retry lost or duplicated the message")
	}
	jsonRequest(http.MethodPost, "/api/v1/messages", `{"chat_id":"missing","text":"delete this failure"}`, http.StatusOK)
	toDelete := history("missing")
	if len(toDelete) != 1 || toDelete[0].SendError == "" {
		t.Fatal("missing failed message for deletion")
	}
	jsonRequest(http.MethodDelete, "/api/v1/messages/failed/"+toDelete[0].ID, "", http.StatusOK)
	restart()
	if len(history("missing")) != 0 {
		t.Fatal("deleted failure reappeared after restart")
	}
	jsonRequest(http.MethodPost, "/api/v1/messages/retry", `{"message_id":"`+toDelete[0].ID+`"}`, http.StatusBadGateway)
	messages = history(chatID)
	if len(messages) != 1 || messages[0].ID != failed.ID || messages[0].SendError != failed.SendError {
		t.Fatal("failed retry did not survive restart without duplicates")
	}
	if _, err := os.Stat(filepath.Join(dir, "frontend.sqlite")); !os.IsNotExist(err) {
		t.Fatal("bot history unexpectedly depends on a frontend database")
	}
}
