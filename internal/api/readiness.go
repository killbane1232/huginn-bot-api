package api

import (
	"encoding/json"
	"net/http"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

type readinessDetails struct {
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	Connected     *bool  `json:"connected"`
	QueueDepth    *int64 `json:"queue_depth"`
	LastPollAgeMS *int64 `json:"last_poll_age_ms"`
}

func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Authorization")
	detailed := len(r.Header.Values("Authorization")) != 0
	if detailed && !s.checkToken(w, r) {
		return
	}
	// No network probe, poll, acknowledgement or consumer registration.
	result, err := s.core.BotUpdate(core.UpdateRequest{Action: "status"})
	state := result.Status
	code := http.StatusServiceUnavailable
	info := readinessDetails{Status: "not_ready"}
	if err != nil || state == nil || state.QueueDepth < 0 ||
		(state.LastPollAgeMS != nil && *state.LastPollAgeMS < 0) {
		// Native errors can contain paths and other sensitive information.
		info.Reason = "status_unavailable"
	} else {
		info.QueueDepth, info.LastPollAgeMS = &state.QueueDepth, state.LastPollAgeMS
		switch {
		case state.LastPollAgeMS == nil:
			info.Reason = "no_successful_poll"
		case *state.LastPollAgeMS >= 60_000:
			info.Reason = "stale_poll"
		case !state.Connected:
			info.Reason = "disconnected"
		default:
			code, info.Status = http.StatusOK, "ready"
		}
		connected := code == http.StatusOK
		info.Connected = &connected
	}
	// Keep the unauthenticated response independent of the diagnostic fields.
	if !detailed {
		body, _ := json.Marshal(map[string]string{"status": info.Status})
		writeJSON(w, code, body)
		return
	}
	body, _ := json.Marshal(info)
	writeJSON(w, code, body)
}
