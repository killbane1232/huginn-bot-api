package api

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

const (
	maxJSONBody   = 1 << 20
	maxFileBytes  = 64 << 20
	maxUploadBody = maxFileBytes + (1 << 20)
	maxLongPoll   = 30 * time.Second
)

type Server struct {
	core      core.Client
	journal   *sql.DB
	sendLocks [64]sync.Mutex
	uploadsMu sync.RWMutex
	token     string
	uploadDir string
	logger    *slog.Logger
	mux       *http.ServeMux
}

func New(client core.Client, token, uploadDir string, logger *slog.Logger) (*Server, error) {
	if client == nil {
		return nil, errors.New("core client is required")
	}
	if token == "" {
		return nil, errors.New("BOT_API_TOKEN is required")
	}
	if uploadDir == "" {
		return nil, errors.New("upload directory is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if err := os.MkdirAll(uploadDir, 0o750); err != nil {
		return nil, errors.New("cannot create upload directory")
	}

	journal, err := openJournal(uploadDir)
	if err != nil {
		return nil, errors.New("cannot open the upload and idempotency journal")
	}
	s := &Server{journal: journal, core: client, token: token, uploadDir: uploadDir, logger: logger, mux: http.NewServeMux()}
	s.routes()
	return s, nil
}

func (s *Server) Close() error {
	return s.journal.Close()
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.health)
	s.mux.Handle("GET /api/v1/me", s.authorize(http.HandlerFunc(s.getMe)))
	s.mux.Handle("GET /api/v1/peers", s.authorize(http.HandlerFunc(s.getPeers)))
	s.mux.Handle("GET /api/v1/messages", s.authorize(http.HandlerFunc(s.getMessages)))
	s.mux.Handle("POST /api/v1/messages", s.authorize(http.HandlerFunc(s.sendMessage)))
	s.mux.Handle("PATCH /api/v1/messages/{message_id}", s.authorize(http.HandlerFunc(s.editMessage)))
	s.mux.Handle("POST /api/v1/messages/retry", s.authorize(http.HandlerFunc(s.retryMessage)))
	s.mux.Handle("DELETE /api/v1/messages/failed/{message_id}", s.authorize(http.HandlerFunc(s.deleteFailedMessage)))
	s.mux.Handle("POST /api/v1/files", s.authorize(http.HandlerFunc(s.sendFile)))
	s.mux.Handle("GET /api/v1/files/cleanup", s.authorize(http.HandlerFunc(s.cleanupUploads)))
	s.mux.Handle("POST /api/v1/files/cleanup", s.authorize(http.HandlerFunc(s.cleanupUploads)))
	s.mux.Handle("GET /api/v1/updates", s.authorize(http.HandlerFunc(s.getUpdate)))
	s.mux.Handle("GET /api/v1/groups", s.authorize(http.HandlerFunc(s.getGroups)))
	s.mux.Handle("POST /api/v1/groups", s.authorize(http.HandlerFunc(s.createGroup)))
	s.mux.Handle("POST /api/v1/groups/invitations", s.authorize(http.HandlerFunc(s.inviteToGroup)))
	s.mux.Handle("POST /api/v1/messages/read", s.authorize(http.HandlerFunc(s.markRead)))
}

func (s *Server) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	s.mux.ServeHTTP(response, request)
}

func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		header := request.Header.Get("Authorization")
		provided := strings.TrimPrefix(header, "Bearer ")
		validFormat := strings.HasPrefix(header, "Bearer ") && provided != ""
		providedHash := sha256.Sum256([]byte(provided))
		expectedHash := sha256.Sum256([]byte(s.token))
		validToken := subtle.ConstantTimeCompare(providedHash[:], expectedHash[:]) == 1
		if !validFormat || !validToken {
			response.Header().Set("WWW-Authenticate", "Bearer")
			writeError(response, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(response, request)
	})
}

func (s *Server) health(response http.ResponseWriter, _ *http.Request) {
	writeJSON(response, http.StatusOK, json.RawMessage(`{"status":"ok"}`))
}

func (s *Server) getMe(response http.ResponseWriter, _ *http.Request) {
	result, err := s.core.GetMe()
	s.respondNative(response, result, err)
}

func (s *Server) getPeers(response http.ResponseWriter, request *http.Request) {
	query := request.URL.Query().Get("q")
	if strings.ContainsRune(query, 0) {
		writeError(response, http.StatusBadRequest, "invalid query")
		return
	}
	result, err := s.core.GetPeers(query)
	s.respondNative(response, result, err)
}

func (s *Server) getMessages(response http.ResponseWriter, request *http.Request) {
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query["before"]) > 1 || (query.Has("before") && query.Has("offset")) {
		writeError(response, http.StatusBadRequest, "invalid history parameters")
		return
	}
	chatID := query.Get("chat_id")
	if !core.ValidID(chatID) {
		writeError(response, http.StatusBadRequest, "chat_id is required")
		return
	}
	maxLimit := 200
	if query.Has("before") {
		maxLimit = 500
	}
	limit, err := queryInt(request, "limit", 50, 1, maxLimit)
	if err != nil {
		writeError(response, http.StatusBadRequest, err.Error())
		return
	}
	if query.Has("before") {
		result, err := s.core.GetHistoryPage(chatID, limit, query.Get("before"))
		if errors.Is(err, core.ErrHistoryCursor) {
			writeError(response, http.StatusBadRequest, err.Error())
			return
		}
		s.respondNative(response, result, err)
		return
	}
	offset, err := queryInt(request, "offset", 0, 0, 1_000_000_000)
	if err != nil {
		writeError(response, http.StatusBadRequest, err.Error())
		return
	}
	result, err := s.core.GetMessages(chatID, limit, offset)
	s.respondNative(response, result, err)
}

type sendMessageRequest struct {
	core.MessageOptions
	ChatID     string `json:"chat_id"`
	Text       string `json:"text"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
}

func (s *Server) sendMessage(response http.ResponseWriter, request *http.Request) {
	var body sendMessageRequest
	if err := decodeJSON(response, request, &body); err != nil {
		writeBodyError(response, err, maxJSONBody)
		return
	}
	if !core.ValidID(body.ChatID) || strings.TrimSpace(body.Text) == "" {
		writeError(response, http.StatusBadRequest, "chat_id and text are required")
		return
	}
	if !core.ValidTTL(body.TTLSeconds) {
		writeError(response, http.StatusBadRequest, "ttl_seconds must be between 0 and 2147483647")
		return
	}
	if err := body.ReplyMarkup.Validate(); err != nil {
		writeError(response, http.StatusBadRequest, err.Error())
		return
	}
	if err := body.ReplyParameters.Validate(); err != nil {
		writeError(response, http.StatusBadRequest, err.Error())
		return
	}
	s.send(response, request, body, nil)
}

func (s *Server) getUpdate(response http.ResponseWriter, request *http.Request) {
	timeoutSeconds, err := queryInt(request, "timeout", 25, 0, int(maxLongPoll/time.Second))
	if err != nil {
		writeError(response, http.StatusBadRequest, err.Error())
		return
	}
	result, err := s.core.GetUpdate(time.Duration(timeoutSeconds) * time.Second)
	if err != nil {
		s.respondNative(response, nil, err)
		return
	}
	if len(result) == 0 {
		writeJSON(response, http.StatusOK, json.RawMessage(`{"event":null}`))
		return
	}
	writeJSON(response, http.StatusOK, json.RawMessage(`{"event":`+string(result)+`}`))
}

func (s *Server) getGroups(response http.ResponseWriter, _ *http.Request) {
	result, err := s.core.GetGroups()
	s.respondNative(response, result, err)
}

func (s *Server) createGroup(response http.ResponseWriter, request *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(response, request, &body); err != nil {
		writeBodyError(response, err, maxJSONBody)
		return
	}
	if !core.ValidID(body.Name) {
		writeError(response, http.StatusBadRequest, "name is required")
		return
	}
	result, err := s.core.CreateGroup(body.Name)
	s.respondNative(response, result, err)
}

func (s *Server) inviteToGroup(response http.ResponseWriter, request *http.Request) {
	var body struct {
		GroupID string `json:"group_id"`
		UserID  string `json:"user_id"`
	}
	if err := decodeJSON(response, request, &body); err != nil {
		writeBodyError(response, err, maxJSONBody)
		return
	}
	if !core.ValidID(body.GroupID) || !core.ValidID(body.UserID) {
		writeError(response, http.StatusBadRequest, "group_id and user_id are required")
		return
	}
	result, err := s.core.InviteToGroup(body.GroupID, body.UserID)
	s.respondNative(response, result, err)
}

func (s *Server) retryMessage(response http.ResponseWriter, request *http.Request) {
	var body struct {
		MessageID string `json:"message_id"`
	}
	if err := decodeJSON(response, request, &body); err != nil {
		writeBodyError(response, err, maxJSONBody)
		return
	}
	if !core.ValidID(body.MessageID) {
		writeError(response, http.StatusBadRequest, "message_id is required")
		return
	}
	result, err := s.core.RetryMessage(body.MessageID)
	s.respondNative(response, result, err)
}

func (s *Server) deleteFailedMessage(response http.ResponseWriter, request *http.Request) {
	messageID := request.PathValue("message_id")
	if !core.ValidID(messageID) {
		writeError(response, http.StatusBadRequest, "message_id is required")
		return
	}
	result, err := s.core.DeleteFailedMessage(messageID)
	if err == nil {
		s.releaseUpload(messageID)
	}
	s.respondNative(response, result, err)
}

func (s *Server) markRead(response http.ResponseWriter, request *http.Request) {
	var body struct {
		MessageID string `json:"message_id"`
	}
	if err := decodeJSON(response, request, &body); err != nil {
		writeBodyError(response, err, maxJSONBody)
		return
	}
	if !core.ValidID(body.MessageID) {
		writeError(response, http.StatusBadRequest, "message_id is required")
		return
	}
	result, err := s.core.MarkRead(body.MessageID)
	s.respondNative(response, result, err)
}

func (s *Server) respondNative(response http.ResponseWriter, result json.RawMessage, err error) {
	if err != nil {
		s.logger.Warn("Huginn core request failed")
		writeError(response, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func writeBodyError(response http.ResponseWriter, err error, limit int64) {
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		writeError(response, http.StatusRequestEntityTooLarge, fmt.Sprintf("request exceeds %d bytes", limit))
		return
	}
	writeError(response, http.StatusBadRequest, err.Error())
}

func decodeJSON(response http.ResponseWriter, request *http.Request, target any) error {
	if request.ContentLength > maxJSONBody {
		return &http.MaxBytesError{Limit: maxJSONBody}
	}
	request.Body = http.MaxBytesReader(response, request.Body, maxJSONBody)
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func queryInt(request *http.Request, name string, defaultValue, minValue, maxValue int) (int, error) {
	value := request.URL.Query().Get(name)
	if value == "" {
		return defaultValue, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < minValue || parsed > maxValue {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, minValue, maxValue)
	}
	return parsed, nil
}

func formInt(request *http.Request, name string, defaultValue int) (int, error) {
	value := request.FormValue(name)
	if value == "" {
		return defaultValue, nil
	}
	return strconv.Atoi(value)
}

func writeJSON(response http.ResponseWriter, status int, body json.RawMessage) {
	response.Header().Set("Content-Type", "application/json")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.WriteHeader(status)
	if len(body) == 0 {
		body = json.RawMessage("null")
	}
	_, _ = response.Write(append(body, '\n'))
}

func writeError(response http.ResponseWriter, status int, message string) {
	body, _ := json.Marshal(map[string]string{"error": message})
	writeJSON(response, status, body)
}

func (s *Server) editMessage(response http.ResponseWriter, request *http.Request) {
	var body core.EditMessageRequest
	if err := decodeJSON(response, request, &body); err != nil {
		writeBodyError(response, err, maxJSONBody)
		return
	}
	id := request.PathValue("message_id")
	if !core.ValidID(id) || (body.ChatID != "" && !core.ValidID(body.ChatID)) || (body.MessageID != "" && body.MessageID != id) || (body.Text == nil && len(body.ReplyMarkup) == 0) {
		writeError(response, http.StatusBadRequest, "message_id and text or reply_markup are required")
		return
	}
	body.MessageID = id
	if body.Text != nil && *body.Text != "" && strings.TrimSpace(*body.Text) == "" {
		writeError(response, http.StatusBadRequest, "message text is empty")
		return
	}
	if body.ExpectedRevision != nil && *body.ExpectedRevision < 0 {
		writeError(response, http.StatusBadRequest, "expected_revision must not be negative")
		return
	}
	if body.ExpectedRevision == nil && body.ExpectedRevisionID != "" {
		writeError(response, http.StatusBadRequest, "expected_revision_id requires expected_revision")
		return
	}
	if body.ExpectedRevision != nil && *body.ExpectedRevision > 0 && body.ExpectedRevisionID == "" {
		writeError(response, http.StatusBadRequest, "edited versions require expected_revision_id")
		return
	}
	if len(body.ReplyMarkup) > 0 {
		var markup *core.InlineKeyboardMarkup
		decoder := json.NewDecoder(strings.NewReader(string(body.ReplyMarkup)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&markup); err != nil {
			writeError(response, http.StatusBadRequest, "invalid reply_markup")
			return
		}
		if err := markup.Validate(); err != nil {
			writeError(response, http.StatusBadRequest, err.Error())
			return
		}
	}
	result, err := s.core.EditMessage(body)
	if err != nil {
		switch err.Error() {
		case "message was changed; reload its latest version":
			writeError(response, http.StatusConflict, err.Error())
			return
		case "message not found":
			writeError(response, http.StatusNotFound, err.Error())
			return
		case "only your own messages can be edited":
			writeError(response, http.StatusForbidden, err.Error())
			return
		case "message belongs to another chat", "message text is empty":
			writeError(response, http.StatusBadRequest, err.Error())
			return
		}
	}
	s.respondNative(response, result, err)
}
