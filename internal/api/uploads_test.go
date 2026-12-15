package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

type recordingCore struct {
	fakeCore
	calls int
	paths []string
}

func (c *recordingCore) SendWithOptions(chat, text string, paths []string, ttl int, options core.MessageOptions) (json.RawMessage, error) {
	c.calls++
	c.paths = append(c.paths, paths...)
	c.messageChat, c.messageText, c.messageTTL = chat, text, ttl
	return json.RawMessage(fmt.Sprintf(`{"status":"ok","message_id":"m%d","message":{"send_error":"recipient not found"}}`, c.calls)), c.err
}

func openServer(t *testing.T, client core.Client, dir string) *Server {
	t.Helper()
	s, err := New(client, "secret-token", dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func doRequest(t *testing.T, s *Server, r *http.Request, key string, want int) *httptest.ResponseRecorder {
	t.Helper()
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, authorized(r))
	if w.Code != want {
		t.Fatalf("unexpected status %d, want %d", w.Code, want)
	}
	return w
}

func fileRequest(t *testing.T, name string, data io.Reader, fields map[string]string) *http.Request {
	t.Helper()
	// Keep the boundary tests small in memory even at the 64 MiB limit.
	var prefix bytes.Buffer
	writer := multipart.NewWriter(&prefix)
	if _, ok := fields["chat_id"]; !ok {
		_ = writer.WriteField("chat_id", "recipient")
	}
	for key, value := range fields {
		_ = writer.WriteField(key, value)
	}
	if _, err := writer.CreateFormFile("file", name); err != nil {
		t.Fatal(err)
	}
	first := prefix.Len()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	body := io.MultiReader(bytes.NewReader(prefix.Bytes()[:first]), data, bytes.NewReader(prefix.Bytes()[first:]))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/files", body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	return r
}

func TestUploadIdentityDeletionAndCleanup(t *testing.T) {
	dir := t.TempDir()
	client := &recordingCore{}
	server := openServer(t, client, dir)
	upload := func(data, key string, want int) *httptest.ResponseRecorder {
		r := fileRequest(t, `C:\folder\Карта`, strings.NewReader(data), map[string]string{"caption": "  текст\x00\n"})
		return doRequest(t, server, r, key, want)
	}
	one := upload("first", "first-key", 200)
	if client.messageText != "  текст\x00\n" {
		t.Fatal("caption changed")
	}
	upload("other", "second-key", 200)
	if len(client.paths) != 2 || client.paths[0] == client.paths[1] {
		t.Fatal("uploads must have independent paths")
	}
	for _, path := range client.paths {
		if filepath.Base(path) != "Карта" {
			t.Fatal("lost original filename")
		}
	}
	_ = server.Close()
	server = openServer(t, client, dir)
	replay := upload("first", "first-key", 200)
	if replay.Header().Get("Idempotency-Replayed") != "true" || replay.Body.String() != one.Body.String() {
		t.Fatal("lost response on multipart replay")
	}
	upload("other", "first-key", 409)
	doRequest(t, server, fileRequest(t, "other", strings.NewReader("first"), nil), "first-key", 409)
	if entries, _ := os.ReadDir(dir); len(entries) != 3 || client.calls != 2 {
		t.Fatal("duplicate/conflicting requests left additional uploads")
	}

	preview := doRequest(t, server, httptest.NewRequest("GET", "/api/v1/files/cleanup?message_id=m1", nil), "", 200)
	var retained cleanupStats
	if err := json.Unmarshal(preview.Body.Bytes(), &retained); err != nil || retained.RetainedFiles != 1 || retained.RetainedBytes != 5 || retained.Files != 0 {
		t.Fatal("preview failed to distinguish the referenced file")
	}
	remove := func(id string, want int) {
		doRequest(t, server, httptest.NewRequest("DELETE", "/api/v1/messages/failed/"+id, nil), "", want)
	}
	client.err = errors.New("delete rejected")
	remove("m1", 502)
	client.err = nil
	if _, err := os.Stat(client.paths[0]); err != nil {
		t.Fatal("failed deletion removed the upload")
	}
	remove("m1", 200)
	upload("first", "first-key", 410)
	if _, err := os.Stat(client.paths[0]); !os.IsNotExist(err) {
		t.Fatal("orphaned upload is still present")
	}
	if data, err := os.ReadFile(client.paths[1]); err != nil || string(data) != "other" {
		t.Fatal("deletion damaged another message")
	}
	// A replacement of equal size must not be unlinked.
	if err := os.WriteFile(client.paths[1], []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	remove("m2", 200)
	sweep := func(method string) cleanupStats {
		var stats cleanupStats
		w := doRequest(t, server, httptest.NewRequest(method, "/api/v1/files/cleanup", nil), "", 200)
		if err := json.Unmarshal(w.Body.Bytes(), &stats); err != nil {
			t.Fatal(err)
		}
		return stats
	}
	if sweep("POST").Skipped != 1 {
		t.Fatal("unexpected cleanup of a replaced file")
	}
	original := filepath.Join(dir, "untracked")
	if err := os.WriteFile(original, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(client.paths[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, client.paths[1]); err != nil {
		t.Fatal(err)
	}
	if sweep("POST").Skipped != 1 {
		t.Fatal("cleanup followed a symlink")
	}
	if err := os.Remove(client.paths[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(client.paths[1], []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if preview := sweep("GET"); preview.Files != 1 || preview.Bytes != 5 {
		t.Fatal("cleanup preview lost recoverable size")
	}
	if _, err := os.Stat(client.paths[1]); err != nil {
		t.Fatal("preview was destructive")
	}
	if sweep("POST").Files != 1 || sweep("GET").Files != 0 {
		t.Fatal("cleanup did not release its record")
	}
	if _, err := os.Stat(original); err != nil {
		t.Fatal("cleanup lost an unregistered copy")
	}
}

func TestConcurrentIdempotencyAndUncertainOutcome(t *testing.T) {
	client := &recordingCore{}
	dir := t.TempDir()
	s := openServer(t, client, dir)
	request := func() *http.Request {
		return httptest.NewRequest("POST", "/api/v1/messages", strings.NewReader(`{"chat_id":"a","text":"hello"}`))
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			r := authorized(request())
			r.Header.Set("Idempotency-Key", "same")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"message_id":"m1"`) {
				t.Error("parallel retry did not get the same message")
			}
		})
	}
	group.Wait()
	if client.calls != 1 {
		t.Fatalf("core called %d times", client.calls)
	}
	doRequest(t, s, httptest.NewRequest("POST", "/api/v1/messages", strings.NewReader(`{"chat_id":"b","text":"hello"}`)), "same", 409)
	doRequest(t, s, request(), strings.Repeat("x", 129), 400)
	// Simulate a process crash between reserving a key and recording native acceptance.
	key, err := s.requestKey("unresolved")
	if err != nil || !s.reserve(httptest.NewRecorder(), key, fingerprint(sendMessageRequest{ChatID: "a", Text: "hello"}, nil)) {
		t.Fatal("could not create unresolved key")
	}
	_ = s.Close()
	s = openServer(t, client, dir)
	doRequest(t, s, request(), "unresolved", 409)
	if client.calls != 1 {
		t.Fatal("ambiguous request was retried")
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) { clear(b); return len(b), nil }

func TestUploadLimits(t *testing.T) {
	s := openServer(t, &recordingCore{}, t.TempDir())
	for _, size := range []int64{maxFileBytes, maxFileBytes + 1, maxUploadBody + 1} {
		want := 413
		if size == maxFileBytes {
			want = 200
		}
		r := fileRequest(t, "file", io.LimitReader(zeros{}, size), map[string]string{"caption": "Пример"})
		doRequest(t, s, r, "", want)
	}
	body := `{"chat_id":"a","text":"x"}`
	for extra, want := range []int{http.StatusOK, http.StatusRequestEntityTooLarge} {
		r := httptest.NewRequest("POST", "/api/v1/messages", strings.NewReader(body+strings.Repeat(" ", maxJSONBody-len(body)+extra)))
		r.ContentLength = -1
		doRequest(t, s, r, "", want)
	}
}

func TestValidateIdentifiersContentAndTTL(t *testing.T) {
	client := &recordingCore{}
	s := openServer(t, client, t.TempDir())
	for _, input := range []struct{ path, body string }{
		{"messages", `{"chat_id":"a\u0000b","text":"x"}`},
		{"messages", `{"chat_id":"a","text":" \t "}`},
		{"messages", `{"chat_id":"  ","text":"x"}`},
		{"messages", `{"chat_id":"a","text":"x","ttl_seconds":2147483648}`},
		{"messages", `{"chat_id":"a","text":"x","ttl_seconds":2147483648,"reply_parameters":{"message_id":"m"}}`},
		{"messages", `{"chat_id":"a","text":"x","reply_parameters":{"message_id":"a\u0000b"}}`},
		{"groups", `{"name":" \t "}`},
		{"groups/invitations", `{"group_id":"g","user_id":"a\u0000b"}`},
		{"messages/read", `{"message_id":"\u0000"}`},
		{"messages/retry", `{"message_id":"\u0000"}`},
	} {
		doRequest(t, s, httptest.NewRequest("POST", "/api/v1/"+input.path, strings.NewReader(input.body)), "", 400)
	}
	for _, fields := range []map[string]string{{"chat_id": "  "}, {"chat_id": "a\x00b"}, {"ttl_seconds": "2147483648"}, {"ttl_seconds": "-1"}} {
		doRequest(t, s, fileRequest(t, "file", strings.NewReader("test"), fields), "", 400)
	}
	if client.calls != 0 {
		t.Fatal("invalid send reached the core")
	}
	doRequest(t, s, fileRequest(t, "file", strings.NewReader("test"), map[string]string{"ttl_seconds": "2147483647"}), "", 200)
	if client.messageTTL != 2147483647 {
		t.Fatal("maximum TTL lost")
	}
}
