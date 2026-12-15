package core

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// InlineKeyboardMarkup implements Telegram's callback-button subset.
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type ReplyParameters struct {
	MessageID string `json:"message_id"`
}

// ValidID rejects identifiers that are blank or would be truncated by C strings.
func ValidID(id string) bool {
	return strings.TrimSpace(id) != "" && !strings.ContainsRune(id, 0) && utf8.ValidString(id)
}

// ValidTTL keeps the same range for every client and native architecture.
func ValidTTL(seconds int) bool {
	return seconds >= 0 && seconds <= math.MaxInt32
}

func (reply *ReplyParameters) Validate() error {
	if reply != nil && !ValidID(reply.MessageID) {
		return fmt.Errorf("reply_parameters.message_id is required")
	}
	return nil
}

type MessageOptions struct {
	ReplyMarkup     *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
	ReplyParameters *ReplyParameters      `json:"reply_parameters,omitempty"`
}

func (markup *InlineKeyboardMarkup) Validate() error {
	if markup == nil {
		return nil
	}
	if markup.InlineKeyboard == nil {
		return fmt.Errorf("inline_keyboard is required")
	}
	for _, row := range markup.InlineKeyboard {
		if len(row) == 0 {
			return fmt.Errorf("inline_keyboard rows must not be empty")
		}
		for _, button := range row {
			if strings.TrimSpace(button.Text) == "" || !utf8.ValidString(button.Text) {
				return fmt.Errorf("button text is required")
			}
			if len(button.CallbackData) < 1 || len(button.CallbackData) > 64 || !utf8.ValidString(button.CallbackData) {
				return fmt.Errorf("callback_data must contain 1-64 UTF-8 bytes")
			}
		}
	}
	return nil
}
