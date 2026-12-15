package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

var consumerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

// A reader may have only one operation in flight. Separate consumer names
// are independent, including while another reader waits in a long poll.
func (s *Server) claimConsumer(w http.ResponseWriter, name string) bool {
	if _, busy := s.consumers.LoadOrStore(name, struct{}{}); busy {
		writeError(w, http.StatusConflict, "consumer already active; use a different consumer name for an independent subscription")
		return false
	}
	return true
}

func (s *Server) updateError(w http.ResponseWriter, err error) {
	if errors.Is(err, core.ErrUpdateCursor) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.respondNative(w, nil, err)
}

func (s *Server) getUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["consumer"]) > 1 || len(query["cursor"]) > 1 || len(query["timeout"]) > 1 {
		writeError(w, http.StatusBadRequest, "invalid polling parameters")
		return
	}
	name := core.LegacyConsumer
	if query.Has("consumer") {
		name = query.Get("consumer")
		if name == core.LegacyConsumer || !consumerName.MatchString(name) {
			writeError(w, http.StatusBadRequest, "invalid or reserved consumer name")
			return
		}
	}
	var cursor *int64
	if query.Has("cursor") {
		n, err := strconv.ParseInt(query.Get("cursor"), 10, 64)
		if name == core.LegacyConsumer || err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "cursor must be a nonnegative integer for a named consumer")
			return
		}
		cursor = &n
	}
	timeout, err := queryInt(r, "timeout", 25, 0, int(maxLongPoll/time.Second))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.claimConsumer(w, name) {
		return
	}
	defer s.consumers.Delete(name)

	result, err := core.PollUpdate(r.Context(), s.core, name, cursor, time.Duration(timeout)*time.Second)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		s.updateError(w, err)
		return
	}
	if name != core.LegacyConsumer {
		raw, err := json.Marshal(result)
		if err != nil {
			writeError(w, http.StatusBadGateway, "invalid update")
			return
		}
		writeJSON(w, http.StatusOK, raw)
		return
	}
	// Preserve the exact legacy response body. There is no client-side
	// confirmation in this mode, so only advance after a successful flush.
	if result.ID == 0 {
		writeJSON(w, http.StatusOK, json.RawMessage(`{"event":null}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Huginn-Update-Id", strconv.FormatInt(result.ID, 10))
	body := append([]byte(`{"event":`), result.Event...)
	body = append(body, '}', '\n')
	if n, err := w.Write(body); err != nil || n != len(body) || r.Context().Err() != nil {
		return
	}
	if err := http.NewResponseController(w).Flush(); err != nil || r.Context().Err() != nil {
		return
	}
	if _, err := s.core.BotUpdate(core.UpdateRequest{Action: "ack", Consumer: name, ID: result.ID}); err != nil {
		s.logger.Warn("legacy update acknowledgement failed; the event may be repeated")
	}
}

func (s *Server) ackUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Consumer string `json:"consumer"`
		ID       int64  `json:"update_id"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeBodyError(w, err, maxJSONBody)
		return
	}
	if !consumerName.MatchString(req.Consumer) || req.Consumer == core.LegacyConsumer || req.ID <= 0 {
		writeError(w, http.StatusBadRequest, "named consumer and positive update_id are required")
		return
	}
	s.changeConsumer(w, r, core.UpdateRequest{Action: "ack", Consumer: req.Consumer, ID: req.ID})
}

func (s *Server) unsubscribe(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("consumer")
	if !consumerName.MatchString(name) {
		writeError(w, http.StatusBadRequest, "invalid consumer name")
		return
	}
	s.changeConsumer(w, r, core.UpdateRequest{Action: "unsubscribe", Consumer: name})
}

func (s *Server) changeConsumer(w http.ResponseWriter, r *http.Request, req core.UpdateRequest) {
	if r.Context().Err() != nil || !s.claimConsumer(w, req.Consumer) {
		return
	}
	defer s.consumers.Delete(req.Consumer)
	if _, err := s.core.BotUpdate(req); err != nil {
		s.updateError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, json.RawMessage(`{"status":"ok"}`))
}
