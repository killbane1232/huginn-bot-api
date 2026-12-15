package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Separate processes exercise the deployed REST service and keep each native
// Reticulum instance isolated, as required by its process-wide registries.
func TestRNSBotAPIEndToEnd(t *testing.T) {
	muninn := os.Getenv("HUGINN_RNS_MUNINN")
	bot := os.Getenv("HUGINN_RNS_BOT")
	library := os.Getenv("HUGINN_CORE_TEST_LIBRARY")
	if muninn == "" || bot == "" || library == "" {
		t.Skip("set HUGINN_RNS_MUNINN, HUGINN_RNS_BOT and HUGINN_CORE_TEST_LIBRARY")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	root := t.TempDir()
	port := func() int {
		t.Helper()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		return listener.Addr().(*net.TCPAddr).Port
	}
	writeConfig := func(dir, settings string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "config")
		if err := os.WriteFile(path, []byte("[reticulum]\n share_instance = No\n enable_transport = Yes\n[interfaces]\n [[Test]]\n enabled = Yes\n"+settings+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	start := func(binary, dir string, overrides map[string]string, stderr io.Writer) func() {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary)
		cmd.Dir = dir
		for _, entry := range os.Environ() {
			name, _, _ := strings.Cut(entry, "=")
			if _, overridden := overrides[name]; !overridden {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		for key, value := range overrides {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		cmd.Stdout, cmd.Stderr = io.Discard, stderr
		if err := cmd.Start(); err != nil {
			t.Fatal("could not start RNS fixture process")
		}
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		stop := func() {
			select {
			case <-done:
				return
			default:
			}
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
		t.Cleanup(stop)
		return stop
	}
	waitFor := func(description string, condition func() bool) {
		t.Helper()
		for !condition() {
			select {
			case <-ctx.Done():
				t.Fatal(description + " timed out")
			case <-time.After(200 * time.Millisecond):
			}
		}
		t.Log(description + " passed")
	}
	rnsPort := port()
	serverDir := filepath.Join(root, "muninn")
	serverConfig := writeConfig(serverDir, fmt.Sprintf(" type = TCPServerInterface\n listen_ip = 127.0.0.1\n listen_port = %d", rnsPort))
	logReader, logWriter := io.Pipe()
	t.Cleanup(func() { _ = logReader.Close(); _ = logWriter.Close() })
	address := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(logReader)
		pattern := regexp.MustCompile(`Muninn native RNS listening on (rns://[a-f0-9]{32})`)
		for scanner.Scan() {
			if match := pattern.FindStringSubmatch(scanner.Text()); match != nil {
				select {
				case address <- match[1]:
				default:
				}
			}
		}
	}()
	start(muninn, serverDir, map[string]string{
		"MUNINN_TRANSPORT": "rns", "MUNINN_RNS_CONFIG": serverConfig,
		"MUNINN_STORE_DRIVER": "sqlite", "MUNINN_STORE_DSN": filepath.Join(serverDir, "muninn.db"),
		"MUNINN_MESH_CONFIG": "",
	}, logWriter)
	var destination string
	select {
	case destination = <-address:
	case <-time.After(20 * time.Second):
		t.Fatal("RNS Muninn did not start")
	}
	const token = "fixture-token"
	httpClient := &http.Client{Timeout: 5 * time.Second}
	request := func(base, method, path string, body io.Reader, contentType string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, body)
		if err != nil {
			t.Fatal("invalid fixture request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", contentType)
		res, err := httpClient.Do(req)
		if err != nil {
			return 0, nil
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		return res.StatusCode, data
	}
	get := func(base, path string) []byte {
		t.Helper()
		status, body := request(base, http.MethodGet, path, nil, "")
		if status != http.StatusOK {
			t.Fatalf("GET fixture endpoint returned status %d", status)
		}
		return body
	}
	startBot := func(name string, apiPort int) (string, func()) {
		t.Helper()
		dir := filepath.Join(root, name)
		config := writeConfig(filepath.Join(dir, "rns"), fmt.Sprintf(" type = TCPClientInterface\n target_host = 127.0.0.1\n target_port = %d", rnsPort))
		base := fmt.Sprintf("http://127.0.0.1:%d", apiPort)
		stop := start(bot, dir, map[string]string{
			"BOT_API_ADDR": fmt.Sprintf("127.0.0.1:%d", apiPort), "BOT_API_TOKEN": token,
			"HUGINN_USERNAME": name, "MUNINN_ADDR": destination, "HUGINN_RNS_CONFIG": config,
			"HUGINN_CORE_LIBRARY": library, "HUGINN_DB_PATH": filepath.Join(dir, "huginn.db"),
			"BOT_API_UPLOAD_DIR": filepath.Join(dir, "uploads"), "HUGINN_CHUNK_TTL": "1w",
		}, io.Discard)
		waitFor("Bot API startup", func() bool {
			status, _ := request(base, http.MethodGet, "/healthz", nil, "")
			return status == http.StatusOK
		})
		return base, stop
	}
	type account struct {
		ID      string `json:"id"`
		PeerID  string `json:"peer_id"`
		PeerKey string `json:"peer_key"`
	}
	identity := func(base string) account {
		t.Helper()
		var me account
		if err := json.Unmarshal(get(base, "/api/v1/me"), &me); err != nil || me.ID == "" || len(me.PeerID) != 32 {
			t.Fatal("missing account or RNS identity")
		}
		return me
	}
	alicePort := port()
	alice, stopAlice := startBot("alice", alicePort)
	bobPort := port()
	bob, stopBob := startBot("bob", bobPort)
	aliceID, bobID := identity(alice), identity(bob)
	// Registration is observed through the connection event. Listing contacts
	// cannot discover a new RNS identity on cores with local-only search.
	for _, base := range []string{alice, bob} {
		waitFor("authenticated RNS peer registration", func() bool {
			var update struct {
				Event struct {
					Type string `json:"type"`
					Data struct {
						State string `json:"state"`
					} `json:"data"`
				} `json:"event"`
			}
			status, raw := request(base, http.MethodGet, "/api/v1/updates?timeout=1", nil, "")
			return status == http.StatusOK && json.Unmarshal(raw, &update) == nil && update.Event.Type == "muninn_connection" && update.Event.Data.State == "connected"
		})
	}
	peerKey := func(me account, other string) string {
		t.Helper()
		if me.PeerKey != "" {
			return me.PeerKey
		}
		// The pinned API predating peer_key exposes registered peers via /peers.
		var peers []struct {
			ID        string `json:"id"`
			Login     string `json:"login"`
			Signature string `json:"signature_key"`
			Flag      string `json:"peer_flag"`
		}
		if err := json.Unmarshal(get(other, "/api/v1/peers"), &peers); err != nil {
			t.Fatal("invalid peer listing")
		}
		for _, peer := range peers {
			if peer.ID == me.PeerID {
				if peer.Flag != "very_thick" {
					t.Fatal("bot registered with an incorrect storage role")
				}
				return peer.Login + ":" + peer.Signature
			}
		}
		t.Fatal("missing peer key")
		return ""
	}
	aliceKey, bobKey := peerKey(aliceID, bob), peerKey(bobID, alice)
	post := func(base, path string, value any) []byte {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		status, body := request(base, http.MethodPost, path, bytes.NewReader(encoded), "application/json")
		if status != http.StatusOK {
			t.Fatalf("POST fixture endpoint returned status %d", status)
		}
		return body
	}
	history := func(base, chat string) []historyMessage {
		t.Helper()
		var messages []historyMessage
		if err := json.Unmarshal(get(base, "/api/v1/messages?chat_id="+url.QueryEscape(chat)), &messages); err != nil {
			t.Fatal("invalid message history")
		}
		return messages
	}
	post(alice, "/api/v1/messages", map[string]string{"chat_id": bobKey, "text": "RNS text fixture"})
	waitFor("RNS text delivery", func() bool {
		for _, message := range history(bob, aliceKey) {
			if message.Text == "RNS text fixture" {
				return true
			}
		}
		return false
	})
	var contacts []struct {
		Login     string `json:"login"`
		Signature string `json:"signature_key"`
	}
	if err := json.Unmarshal(get(alice, "/api/v1/peers?q=bob"), &contacts); err != nil || len(contacts) != 1 || contacts[0].Login+":"+contacts[0].Signature != bobKey {
		t.Fatal("resolved RNS peer not found in contacts")
	}
	payload := []byte("RNS file fixture")
	uploadFile := func(base, chatID string) {
		t.Helper()
		var upload bytes.Buffer
		writer := multipart.NewWriter(&upload)
		if err := writer.WriteField("chat_id", chatID); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("file", "отчёт.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		status, _ := request(base, http.MethodPost, "/api/v1/files", &upload, writer.FormDataContentType())
		if status != http.StatusOK {
			t.Fatalf("file upload returned status %d", status)
		}
	}
	uploadFile(alice, bobKey)
	waitFor("RNS attachment delivery", func() bool {
		for _, message := range history(bob, aliceKey) {
			for _, file := range message.Files {
				if data, err := os.ReadFile(file.Path); err == nil && bytes.Equal(data, payload) && file.Filename == "отчёт.txt" {
					return true
				}
			}
		}
		return false
	})
	var group struct {
		UID string `json:"uid"`
	}
	if err := json.Unmarshal(post(bob, "/api/v1/groups", map[string]string{"name": "fixture group"}), &group); err != nil || group.UID == "" {
		t.Fatal("RNS group creation failed")
	}
	stopBob()
	bob, _ = startBot("bob", bobPort)
	if identity(bob) != bobID {
		t.Fatal("RNS identity changed after restart")
	}
	if len(history(bob, aliceKey)) != 2 {
		t.Fatal("RNS history did not survive restart")
	}
	var groups []struct {
		UID string `json:"uid"`
	}
	if err := json.Unmarshal(get(bob, "/api/v1/groups"), &groups); err != nil || len(groups) != 1 || groups[0].UID != group.UID {
		t.Fatal("RNS group did not survive restart")
	}
	post(bob, "/api/v1/messages", map[string]string{"chat_id": aliceKey, "text": "RNS reply after restart"})
	waitFor("RNS reply after restart", func() bool {
		for _, message := range history(alice, bobKey) {
			if message.Text == "RNS reply after restart" {
				return true
			}
		}
		return false
	})
	// Alice's own text and attachment precede Bob's reply in the journal.
	// The first message the bot actually sees must be Bob's.
	waitFor("incoming reply without outgoing echoes", func() bool {
		var update struct {
			Event struct {
				Type string          `json:"type"`
				Data json.RawMessage `json:"data"`
			} `json:"event"`
		}
		if err := json.Unmarshal(get(alice, "/api/v1/updates?timeout=0"), &update); err != nil {
			t.Fatal("invalid update response")
		}
		switch update.Event.Type {
		case "peers", "muninn_connection":
			return false
		case "message":
			var msg struct {
				Author string `json:"author_key"`
				Text   string `json:"text"`
			}
			if json.Unmarshal(update.Event.Data, &msg) != nil || msg.Author != bobKey || msg.Text != "RNS reply after restart" {
				t.Fatal("expected only the incoming reply")
			}
			return true
		default:
			t.Fatal("expected the incoming reply after the outgoing messages")
			return false
		}
	})
	// A group is unknown locally until its invitation arrives. This exercises
	// failed file retries with a real recipient becoming available over RNS.
	uploadFile(alice, group.UID)
	messages := history(alice, group.UID)
	if len(messages) != 1 || messages[0].SendError == "" || len(messages[0].Files) != 1 {
		t.Fatal("expected one failed attachment before the group invitation")
	}
	failed := messages[0]
	// Deleting another failed upload with the same name must not break retry.
	uploadFile(alice, group.UID)
	duplicates := history(alice, group.UID)
	if len(duplicates) != 2 {
		t.Fatal("expected independent failed attachments")
	}
	for _, duplicate := range duplicates {
		if duplicate.ID == failed.ID {
			continue
		}
		if len(duplicate.Files) != 1 || duplicate.Files[0].Path == failed.Files[0].Path {
			t.Fatal("same named uploads unexpectedly share storage")
		}
		if status, _ := request(alice, http.MethodDelete, "/api/v1/messages/failed/"+duplicate.ID, nil, ""); status != http.StatusOK {
			t.Fatal("failed to delete duplicate attachment")
		}
		if _, err := os.Stat(duplicate.Files[0].Path); !os.IsNotExist(err) {
			t.Fatal("duplicate attachment left behind")
		}
	}
	post(bob, "/api/v1/groups/invitations", map[string]string{"group_id": group.UID, "user_id": aliceKey})
	waitFor("RNS group invitation", func() bool {
		return json.Unmarshal(get(alice, "/api/v1/groups"), &groups) == nil && len(groups) == 1 && groups[0].UID == group.UID
	})
	path := failed.Files[0].Path
	retry := map[string]string{"message_id": failed.ID}
	if err := os.Rename(path, path+".unavailable"); err != nil {
		t.Fatal("failed to move fixture attachment")
	}
	encoded, _ := json.Marshal(retry)
	if status, _ := request(alice, http.MethodPost, "/api/v1/messages/retry", bytes.NewReader(encoded), "application/json"); status != http.StatusBadGateway {
		t.Fatal("unavailable attachment was accepted for retry")
	}
	messages = history(alice, group.UID)
	if len(messages) != 1 || messages[0].ID != failed.ID || messages[0].SendError != failed.SendError {
		t.Fatal("unsuccessful retry lost or duplicated the message")
	}
	if err := os.Rename(path+".unavailable", path); err != nil {
		t.Fatal("failed to restore fixture attachment")
	}
	var result struct {
		Status  string         `json:"status"`
		Message historyMessage `json:"message"`
	}
	if err := json.Unmarshal(post(alice, "/api/v1/messages/retry", retry), &result); err != nil {
		t.Fatal("invalid retry response")
	}
	if result.Status != "ok" || result.Message.ID != failed.ID || !result.Message.Timestamp.Equal(failed.Timestamp) || result.Message.SendError != "" || len(result.Message.Files) != 1 || result.Message.Files[0].TotalChunks == 0 || result.Message.Files[0].Filename != "отчёт.txt" {
		t.Fatal("retry did not preserve message identity and queue the attachment")
	}
	if status, _ := request(alice, http.MethodPost, "/api/v1/messages/retry", bytes.NewReader(encoded), "application/json"); status != http.StatusBadGateway {
		t.Fatal("a queued attachment was retried twice")
	}
	if status, _ := request(alice, http.MethodDelete, "/api/v1/messages/failed/"+failed.ID, nil, ""); status != http.StatusBadGateway {
		t.Fatal("a queued attachment was deleted as a failure")
	}
	stopAlice()
	alice, _ = startBot("alice", alicePort)
	messages = history(alice, group.UID)
	if len(messages) != 1 || messages[0].ID != failed.ID || messages[0].SendError != "" {
		t.Fatal("successful retry did not survive restart without duplicates")
	}
}
