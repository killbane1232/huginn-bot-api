package core

import (
	"encoding/json"
	"errors"
	"time"
)

var ErrHistoryCursor = errors.New("invalid history cursor")

// Client is the subset of the Huginn C ABI exposed by the Bot API.
type Client interface {
	Close() error
	GetMe() (json.RawMessage, error)
	GetPeers(query string) (json.RawMessage, error)
	GetMessages(chatID string, limit, offset int) (json.RawMessage, error)
	GetHistoryPage(chatID string, limit int, before string) (json.RawMessage, error)
	SendMessage(chatID, text string, ttlSeconds int) (json.RawMessage, error)
	SendWithMarkup(chatID, text string, files []string, ttlSeconds int, markup *InlineKeyboardMarkup) (json.RawMessage, error)
	SendWithOptions(chatID, text string, files []string, ttlSeconds int, options MessageOptions) (json.RawMessage, error)
	SendFile(chatID, caption, path string, ttlSeconds int) (json.RawMessage, error)
	EditMessage(request EditMessageRequest) (json.RawMessage, error)
	RetryMessage(messageID string) (json.RawMessage, error)
	DeleteFailedMessage(messageID string) (json.RawMessage, error)
	GetUpdate(timeout time.Duration) (json.RawMessage, error)
	GetGroups() (json.RawMessage, error)
	CreateGroup(name string) (json.RawMessage, error)
	InviteToGroup(groupID, userID string) (json.RawMessage, error)
	MarkRead(messageID string) (json.RawMessage, error)
}

type Options struct {
	LibraryPath string
	Username    string
	MuninnAddr  string
	RNSConfig   string
	Database    string
	ChunkTTL    string
}

type EditMessageRequest struct {
	MessageID          string          `json:"message_id"`
	ChatID             string          `json:"chat_id,omitempty"`
	Text               *string         `json:"text,omitempty"`
	ReplyMarkup        json.RawMessage `json:"reply_markup,omitempty"`
	ExpectedRevision   *int64          `json:"expected_revision,omitempty"`
	ExpectedRevisionID string          `json:"expected_revision_id,omitempty"`
}
