package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBotPeerFlagIsAlwaysVeryThick(t *testing.T) {
	if botPeerFlag != "very_thick" {
		t.Fatalf("botPeerFlag = %q, want very_thick", botPeerFlag)
	}
}

func TestOpenRequiresRNSBeforeLoadingLibrary(t *testing.T) {
	opts := Options{LibraryPath: "unused", Username: "test-bot", MuninnAddr: "https://example.test", RNSConfig: "config"}
	if _, err := Open(opts); err == nil || !strings.Contains(err.Error(), "MUNINN_ADDR") {
		t.Fatal("expected invalid RNS destination")
	}
	opts.MuninnAddr = "rns://0123456789abcdef0123456789abcdef"
	opts.RNSConfig = ""
	if _, err := Open(opts); err == nil || !strings.Contains(err.Error(), "RNS configuration") {
		t.Fatal("expected missing RNS configuration")
	}
}

func offlineOptions(t *testing.T, library, username string) Options {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte("[reticulum]\n  share_instance = No\n  enable_transport = No\n[interfaces]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return Options{LibraryPath: library, Username: username, MuninnAddr: "rns://0123456789abcdef0123456789abcdef", RNSConfig: path, Database: filepath.Join(dir, "core.db"), ChunkTTL: "1w"}
}

func TestNativeInlineKeyboardPersistsAcrossRestart(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("set HUGINN_CORE_TEST_LIBRARY to a rebuilt core")
	}
	options := offlineOptions(t, library, "keyboard-bot")
	client, err := Open(options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	keyboard := &InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{{{Text: "Карта", CallbackData: "map:2:9"}}}}
	path := filepath.Join(t.TempDir(), "map.txt")
	if err := os.WriteFile(path, []byte("map"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, files := range [][]string{nil, {path}} {
		if _, err := client.SendWithOptions("unknown-recipient", "Choose", files, 120, MessageOptions{ReplyMarkup: keyboard, ReplyParameters: &ReplyParameters{MessageID: "original"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	client, err = Open(options)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := client.GetMessages("unknown-recipient", 64, 0)
	if err != nil {
		t.Fatal(err)
	}
	var messages []struct {
		ReplyMarkup     *InlineKeyboardMarkup `json:"reply_markup"`
		ReplyParameters *ReplyParameters      `json:"reply_parameters"`
		SendError       string                `json:"send_error"`
		Files           []json.RawMessage     `json:"files"`
	}
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("stored %d messages", len(messages))
	}
	attachments := 0
	for _, message := range messages {
		if message.ReplyParameters == nil || message.ReplyParameters.MessageID != "original" {
			t.Fatal("native ABI lost reply reference")
		}
		if message.ReplyMarkup == nil || message.ReplyMarkup.InlineKeyboard[0][0].CallbackData != "map:2:9" || message.SendError != "recipient not found" {
			t.Fatal("native ABI lost keyboard")
		}
		attachments += len(message.Files)
	}
	if attachments != 1 {
		t.Fatal("native ABI lost attachment")
	}
}

func TestNativeSendAcceptsUnknownRecipientAndCommitsBeforeSuccess(t *testing.T) {
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if library == "" {
		t.Skip("set HUGINN_CORE_TEST_LIBRARY to a rebuilt core")
	}
	client, err := Open(offlineOptions(t, library, "test-bot"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.SendMessage("unknown-recipient", "draft", 120); err != nil {
		t.Fatal("unknown recipient was not saved locally:", err)
	}
	failedRaw, err := client.GetMessages("unknown-recipient", 64, 0)
	if err != nil {
		t.Fatal(err)
	}
	var failed []struct {
		MsgID      string `json:"msg_id"`
		SendError  string `json:"send_error"`
		TTLSeconds int    `json:"ttl_seconds"`
	}
	if err := json.Unmarshal(failedRaw, &failed); err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].MsgID == "" || failed[0].SendError != "recipient not found" || failed[0].TTLSeconds != 120 {
		t.Fatal("accepted failure is missing from local history or lost its TTL")
	}
	raw, err := client.CreateGroup("delivery regression")
	if err != nil {
		t.Fatal(err)
	}
	var group struct {
		UID string `json:"uid"`
	}
	if err := json.Unmarshal(raw, &group); err != nil || group.UID == "" {
		t.Fatal("group creation failed")
	}
	if _, err := client.SendFile(group.UID, "attachment", filepath.Join(t.TempDir(), "missing.txt"), 0); err == nil {
		t.Fatal("missing attachment reported success")
	}
	if _, err := client.SendMessage(group.UID, "durably queued", 0); err != nil {
		t.Fatal(err)
	}
	raw, err = client.GetMessages(group.UID, 64, 0)
	if err != nil {
		t.Fatal(err)
	}
	var history []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Text != "durably queued" {
		t.Fatal("send returned success before committing message")
	}
}
