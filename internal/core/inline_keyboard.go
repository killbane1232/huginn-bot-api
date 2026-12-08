package core

import (
	"fmt"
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

func (reply *ReplyParameters) Validate() error {
	if reply != nil && (strings.TrimSpace(reply.MessageID) == "" || !utf8.ValidString(reply.MessageID)) {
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
