package api

import (
	"bytes"
	"database/sql"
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
		ID          string `json:"file_id"`
		Path        string `json:"file_path"`
		Filename    string `json:"filename"`
		TotalChunks int    `json:"total_chunks"`
	} `json:"files"`
}

func TestNativeHTTPFileAndMessageTTL(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("set HUGINN_CORE_TEST_LIBRARY to a rebuilt core")
	}
	options := offlineOptions(t, library, "ttl-bot")
	options.ChunkTTL = "1d"
	client, err := core.Open(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	server := openServer(t, client, t.TempDir())

	// A local group has a known encryption key even without a directory.
	// With no network peer, both copies stay available for inspection.
	raw, err := client.CreateGroup("fixture")
	var group struct {
		UID string `json:"uid"`
	}
	if err != nil || json.Unmarshal(raw, &group) != nil || group.UID == "" {
		t.Fatal("group creation failed")
	}
	dsn := url.URL{Scheme: "file", Path: options.Database, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkTTL := func(t *testing.T, id string, wantTTL, wantCount int) {
		t.Helper()
		for _, table := range []string{"chunks", "pending_chunks"} {
			var total, matching int
			query := "SELECT count(*), count(*) FILTER (WHERE ttl_seconds = ?) FROM " + table + " WHERE file_id = ?"
			err := db.QueryRow(query, wantTTL, id).Scan(&total, &matching)
			if err != nil {
				t.Fatal(err)
			}
			if total == 0 || matching != total {
				t.Fatalf("%s: %d of %d chunks have TTL %d", table, matching, total, wantTTL)
			}
			if wantCount > 0 && total != wantCount {
				t.Fatalf("%s: got %d chunks, want %d", table, total, wantCount)
			}
		}
	}
	for _, tc := range []struct {
		name, field string
		messageTTL  int
	}{{"configured", "", 86400}, {"zero", "0", 86400}, {"explicit", "1234", 1234}} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]string{"chat_id": group.UID, "caption": "fixture"}
			if tc.field != "" {
				fields["ttl_seconds"] = tc.field
			}
			request := fileRequest(t, "sample.bin", bytes.NewReader(make([]byte, 4096)), fields)
			response := doRequest(t, server, request, "", http.StatusOK)
			var receipt struct {
				Message historyMessage `json:"message"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			msg := receipt.Message
			if msg.ID == "" || msg.SendError != "" || len(msg.Files) != 1 || msg.Files[0].ID == "" || msg.Files[0].TotalChunks < 2 {
				t.Fatal("expected a queued message and a multi-chunk attachment")
			}
			checkTTL(t, msg.ID, tc.messageTTL, 0)
			checkTTL(t, msg.Files[0].ID, 31536000, msg.Files[0].TotalChunks)
		})
	}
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
	var server *Server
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
		if server != nil {
			_ = server.Close()
		}
		if client != nil {
			_ = client.Close()
		}
	}()
	open()
	request := func(method, path string, body io.Reader, contentType string, status int) []byte {
		t.Helper()
		r := authorized(httptest.NewRequest(method, path, body))
		r.Header.Set("Content-Type", contentType)
		if path == "/api/v1/files" {
			r.Header.Set("Idempotency-Key", "fixture-attachment")
		}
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
	stop := func() {
		t.Helper()
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
		if err := client.Close(); err != nil {
			t.Fatal(err)
		}
	}
	restart := func() {
		t.Helper()
		stop()
		open()
	}
	// The first event confirms that the bridge subscribed before the send.
	if event, err := client.GetUpdate(time.Second); err != nil || len(event) == 0 {
		t.Fatal("core event loop did not start")
	}
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	for name, value := range map[string]string{"chat_id": chatID, "caption": "saved\x00attachment", "ttl_seconds": "1234"} {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("file", "приложение")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "attachment contents"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	attachment := func(status int) []byte {
		return request(http.MethodPost, "/api/v1/files", bytes.NewReader(body.Bytes()), writer.FormDataContentType(), status)
	}
	raw := attachment(http.StatusOK)
	var accepted struct {
		Status    string `json:"status"`
		Queued    *bool  `json:"queued"`
		ID        string `json:"message_id"`
		SendError string `json:"send_error"`
	}
	if err := json.Unmarshal(raw, &accepted); err != nil || accepted.Status != "ok" {
		t.Fatal("unknown recipient was not accepted locally")
	}
	if accepted.Queued == nil || *accepted.Queued || accepted.SendError != "recipient not found" || accepted.ID == "" {
		t.Fatal("the local receipt does not distinguish a failed upload from a queued message")
	}
	messages := history(chatID)
	if len(messages) != 1 {
		t.Fatal("accepted upload is missing from history")
	}
	failed := messages[0]
	if failed.ID != accepted.ID {
		t.Fatal("receipt and history disagree on the retry ID")
	}
	if failed.ID == "" || failed.ChatID != chatID || failed.Text != "saved\x00attachment" || failed.SendError != "recipient not found" || failed.TTLSeconds != 1234 || len(failed.Files) != 1 || failed.Files[0].TotalChunks != 0 {
		t.Fatal("saved failure lost message fields or prematurely queued its attachment")
	}
	if failed.Files[0].Filename != "приложение" || filepath.Base(failed.Files[0].Path) != "приложение" {
		t.Fatal("original filename lost")
	}
	// Queue a real group message and edit next to the failed upload. All three
	// are local receipts, not incoming commands, even after a restart.
	groupJSON, err := client.CreateGroup("fixture")
	var group struct {
		UID string `json:"uid"`
	}
	if err != nil || json.Unmarshal(groupJSON, &group) != nil || group.UID == "" {
		t.Fatal("group creation failed")
	}
	jsonRequest(http.MethodPost, "/api/v1/messages", `{"chat_id":"`+group.UID+`","text":"fixture"}`, http.StatusOK)
	sent := history(group.UID)
	if len(sent) != 1 || sent[0].ID == "" || sent[0].SendError != "" {
		t.Fatal("missing queued group message")
	}
	jsonRequest(http.MethodPatch, "/api/v1/messages/"+sent[0].ID, `{"text":"edited fixture"}`, http.StatusOK)
	stop()
	incoming := seedIncomingUpdates(t, options, 1)
	open()
	checkIncomingAfterOwnUpdates(t, server, incoming[0])
	if edited := history(group.UID); len(edited) != 1 || edited[0].ID != sent[0].ID || edited[0].Text != "edited fixture" {
		t.Fatal("filtering updates lost an outgoing edit from history")
	}
	if !bytes.Equal(attachment(http.StatusOK), raw) {
		t.Fatal("idempotent submission after restart did not replay the acceptance")
	}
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
	jsonRequest(http.MethodDelete, "/api/v1/messages/failed/"+failed.ID, "", http.StatusOK)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("deleting an unrecoverable message left its attachment")
	}
	attachment(http.StatusGone)
	if len(history(chatID)) != 0 {
		t.Fatal("a replay recreated a deleted attachment")
	}
	for _, extra := range []string{"", `,"reply_parameters":{"message_id":"old"}`} {
		response := jsonRequest(http.MethodPost, "/api/v1/messages", `{"chat_id":"missing","text":"a\u0000b","ttl_seconds":2147483647`+extra+"}", http.StatusOK)
		var sent struct {
			Message historyMessage `json:"message"`
		}
		if err := json.Unmarshal(response, &sent); err != nil || sent.Message.Text != "a\x00b" || sent.Message.TTLSeconds != 2147483647 {
			t.Fatal("JSON send lost text or TTL")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "frontend.sqlite")); !os.IsNotExist(err) {
		t.Fatal("bot history unexpectedly depends on a frontend database")
	}
}
