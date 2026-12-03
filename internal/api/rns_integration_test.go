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
	"net/http/httptest"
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
		ID     string `json:"id"`
		PeerID string `json:"peer_id"`
	}
	identity := func(base string) account {
		t.Helper()
		var me account
		if err := json.Unmarshal(get(base, "/api/v1/me"), &me); err != nil || me.ID == "" || len(me.PeerID) != 32 {
			t.Fatal("missing account or RNS identity")
		}
		return me
	}
	alice, _ := startBot("alice", port())
	bobPort := port()
	bob, stopBob := startBot("bob", bobPort)
	aliceID, bobID := identity(alice), identity(bob)
	contacts := make(map[string]string)
	for base, remote := range map[string]string{alice: bobID.PeerID, bob: aliceID.PeerID} {
		waitFor("authenticated RNS peer registration", func() bool {
			var peers []struct {
				ID        string `json:"id"`
				Login     string `json:"login"`
				Signature string `json:"signature_key"`
				Flag      string `json:"peer_flag"`
			}
			status, raw := request(base, http.MethodGet, "/api/v1/peers", nil, "")
			if status != http.StatusOK || json.Unmarshal(raw, &peers) != nil {
				return false
			}
			for _, peer := range peers {
				if peer.ID == remote {
					if peer.Flag != "very_thick" {
						t.Fatal("bot registered with an incorrect storage role")
					}
					contacts[base] = peer.Login + ":" + peer.Signature
					return true
				}
			}
			return false
		})
	}
	aliceKey, bobKey := contacts[bob], contacts[alice]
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
	payload := []byte("RNS file fixture")
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	_ = writer.WriteField("chat_id", bobKey)
	part, err := writer.CreateFormFile("file", "fixture.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(payload)
	_ = writer.Close()
	status, _ := request(alice, http.MethodPost, "/api/v1/files", &upload, writer.FormDataContentType())
	if status != http.StatusOK {
		t.Fatalf("file upload returned status %d", status)
	}
	waitFor("RNS attachment delivery", func() bool {
		for _, message := range history(bob, aliceKey) {
			for _, file := range message.Files {
				if data, err := os.ReadFile(file.Path); err == nil && bytes.Equal(data, payload) {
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
	bob, stopBob = startBot("bob", bobPort)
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
	// An explicit HTTP address must replace saved RNS candidates without losing
	// history or groups. A legacy single-address constructor would mix both.
	stopBob()
	httpMuninn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/peers" {
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer httpMuninn.Close()
	destination = httpMuninn.URL
	bob, _ = startBot("bob", bobPort)
	if len(history(bob, aliceKey)) != 3 {
		t.Fatal("transport switch lost message history")
	}
	if err := json.Unmarshal(get(bob, "/api/v1/groups"), &groups); err != nil || len(groups) != 1 || groups[0].UID != group.UID {
		t.Fatal("transport switch lost groups")
	}
}
