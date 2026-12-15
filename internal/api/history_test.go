package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

func TestHistoryPaginationParameters(t *testing.T) {
	for _, tc := range []struct {
		query  string
		err    error
		status int
		want   string
	}{
		{"&offset=0&limit=200", nil, 200, "[]"},
		{"&limit=201", nil, 400, ""},
		{"&before=&limit=500", nil, 200, `{"messages":[]}`},
		{"&before=&limit=501", nil, 400, ""},
		{"&before=&offset=0", nil, 400, ""},
		{"&before=one&before=two", nil, 400, ""},
		{"&before=%XX", nil, 400, ""},
		{"&before=invalid", core.ErrHistoryCursor, 400, ""},
		{"&before=", errors.New("read error"), 502, ""},
		{"", errors.New("read error"), 502, ""},
	} {
		s := openServer(t, &fakeCore{err: tc.err}, t.TempDir())
		r := httptest.NewRequest("GET", "/api/v1/messages?chat_id=chat"+tc.query, nil)
		w := doRequest(t, s, r, "", tc.status)
		if tc.want != "" && strings.TrimSpace(w.Body.String()) != tc.want {
			t.Fatal("wrong history response shape")
		}
	}
}

func TestNativeHTTPHistoryCursorAcrossInsert(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("requires rebuilt native library")
	}
	opts := offlineOptions(t, library, "history-bot")
	client, err := core.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	s := openServer(t, client, t.TempDir())
	send := func() string {
		t.Helper()
		w := doRequest(t, s, httptest.NewRequest("POST", "/api/v1/messages", strings.NewReader(`{"chat_id":"unknown","text":"fixture"}`)), "", 200)
		var ack struct {
			ID string `json:"message_id"`
		}
		if json.Unmarshal(w.Body.Bytes(), &ack) != nil || ack.ID == "" {
			t.Fatal("missing message ID")
		}
		return ack.ID
	}
	const path = "/api/v1/messages?chat_id=unknown&limit=1"
	page := func(before, wantID string) string {
		t.Helper()
		w := doRequest(t, s, httptest.NewRequest("GET", path+"&before="+url.QueryEscape(before), nil), "", 200)
		var got struct {
			Messages []historyMessage `json:"messages"`
			Next     string           `json:"next_cursor"`
		}
		if json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Messages) != 1 || got.Messages[0].ID != wantID {
			t.Fatal("missing or repeated message")
		}
		return got.Next
	}
	first, second := send(), send()
	before := page("", second)
	if before == "" {
		t.Fatal("missing cursor")
	}
	send()
	if page(before, first) != "" {
		t.Fatal("unexpected cursor on last page")
	}
	doRequest(t, s, httptest.NewRequest("GET", path+"&before=invalid", nil), "", 400)
	doRequest(t, s, httptest.NewRequest("GET", "/api/v1/messages?chat_id=other&before="+url.QueryEscape(before), nil), "", 400)

	// A corrupt row must produce an error instead of silently ending pagination.
	db, err := sql.Open("sqlite", opts.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("UPDATE messages SET data='{}'"); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "&before="} {
		doRequest(t, s, httptest.NewRequest("GET", path+suffix, nil), "", 502)
	}
}
