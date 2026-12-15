package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

type readinessProbe struct {
	fakeCore
	status *core.TransportStatus
	calls  []core.UpdateRequest
}

func (p *readinessProbe) BotUpdate(req core.UpdateRequest) (core.Update, error) {
	p.calls = append(p.calls, req)
	return core.Update{Status: p.status, Event: json.RawMessage(`{"private":true}`)}, p.err
}

func TestReadinessLossAndRecovery(t *testing.T) {
	probe := &readinessProbe{}
	s := newTestServer(t, probe)
	fresh, stale := int64(123), int64(60_000)
	for _, step := range []struct {
		connected bool
		age       *int64
		code      int
		reason    string
	}{
		{false, nil, 503, "no_successful_poll"},
		{true, &fresh, 200, ""},
		{false, &fresh, 503, "disconnected"},
		{false, &stale, 503, "stale_poll"},
		{true, &fresh, 200, ""},
	} {
		probe.status = &core.TransportStatus{Connected: step.connected, LastPollAgeMS: step.age, QueueDepth: 135}
		want := "not_ready"
		if step.code == 200 {
			want = "ready"
		}
		before := len(probe.calls)
		health := httptest.NewRecorder()
		s.ServeHTTP(health, httptest.NewRequest("GET", "/healthz", nil))
		if health.Code != 200 || strings.TrimSpace(health.Body.String()) != `{"status":"ok"}` || len(probe.calls) != before {
			t.Fatal("liveness must not depend on the core")
		}
		for _, detailed := range []bool{false, true} {
			r := httptest.NewRequest("GET", "/readyz", nil)
			if detailed {
				authorized(r)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != step.code || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Vary") != "Authorization" {
				t.Fatal("incorrect readiness code or cache policy")
			}
			if !detailed {
				if strings.TrimSpace(w.Body.String()) != `{"status":"`+want+`"}` {
					t.Fatal("unexpected public details")
				}
				continue
			}
			var data readinessDetails
			if json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Status != want || data.Reason != step.reason ||
				data.Connected == nil || *data.Connected != step.connected || data.QueueDepth == nil || *data.QueueDepth != 135 ||
				(data.LastPollAgeMS == nil) != (step.age == nil) || (step.age != nil && *data.LastPollAgeMS != *step.age) ||
				strings.Contains(w.Body.String(), "private") {
				t.Fatal("unexpected authenticated details")
			}
		}
		if len(probe.calls) != before+2 {
			t.Fatal("expected a single snapshot per request")
		}
	}
	for _, req := range probe.calls {
		raw, _ := json.Marshal(req)
		if string(raw) != `{"action":"status"}` {
			t.Fatal("readiness accessed an event subscription")
		}
	}
}

func TestReadinessUnavailableAndInvalidCredentials(t *testing.T) {
	probe := &readinessProbe{}
	s := newTestServer(t, probe)
	for _, values := range [][]string{{""}, {"Basic wrong"}, {"Bearer wrong"}, {"Bearer secret-token", "Bearer wrong"}} {
		r := httptest.NewRequest("GET", "/readyz", nil)
		r.Header["Authorization"] = values
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 401 || w.Header().Get("WWW-Authenticate") != "Bearer" || len(probe.calls) != 0 {
			t.Fatal("invalid credentials reached the core")
		}
	}
	negative := int64(-1)
	for _, step := range []struct {
		status *core.TransportStatus
		err    error
	}{
		{&core.TransportStatus{Connected: true}, errors.New("private diagnostic")},
		{nil, nil},
		{&core.TransportStatus{QueueDepth: -1}, nil},
		{&core.TransportStatus{LastPollAgeMS: &negative}, nil},
	} {
		probe.status, probe.err = step.status, step.err
		for _, detailed := range []bool{false, true} {
			r := httptest.NewRequest("GET", "/readyz", nil)
			if detailed {
				authorized(r)
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			want := `{"status":"not_ready"}`
			if detailed {
				want = `{"status":"not_ready","reason":"status_unavailable","connected":null,"queue_depth":null,"last_poll_age_ms":null}`
			}
			if w.Code != 503 || strings.TrimSpace(w.Body.String()) != want {
				t.Fatal("unexpected unavailable status or sensitive details")
			}
		}
	}
}

func TestNativeReadinessLeavesEventsAndConsumersUntouched(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("requires rebuilt native library")
	}
	opts := offlineOptions(t, library, "readiness-bot")
	client, err := core.Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	s := openServer(t, client, t.TempDir())
	if _, err := client.SendMessage("unknown", "fixture", 120); err != nil {
		t.Fatal("failed to create a pending event")
	}
	dsn := url.URL{Scheme: "file", Path: opts.Database, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	check := func() {
		t.Helper()
		var readers, messages int
		err := db.QueryRow("SELECT (SELECT count(*) FROM bot_consumers), (SELECT count(*) FROM bot_updates WHERE kind='message')").Scan(&readers, &messages)
		if err != nil || readers != 0 || messages != 1 {
			t.Fatal("unexpected consumers or retained messages")
		}
	}
	check()
	for range 3 {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if w.Code != 503 {
			t.Fatal("offline core reported ready")
		}
		w = doRequest(t, s, httptest.NewRequest(http.MethodGet, "/readyz?consumer=probe", nil), "", 503)
		var details readinessDetails
		if json.Unmarshal(w.Body.Bytes(), &details) != nil || details.Reason != "no_successful_poll" ||
			details.QueueDepth == nil || *details.QueueDepth < 1 || details.LastPollAgeMS != nil {
			t.Fatal("missing offline diagnostics")
		}
		check()
	}
}
