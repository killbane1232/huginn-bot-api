package api

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Keep the ledger with the uploads. The native database belongs to the core.
func openJournal(uploadDir string) (*sql.DB, error) {
	dir, err := filepath.Abs(filepath.Join(uploadDir, ".bot-api"))
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "journal.db")}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA synchronous=FULL;
	CREATE TABLE IF NOT EXISTS requests (
		key_hash BLOB PRIMARY KEY, body_hash BLOB NOT NULL,
		message_id TEXT, response BLOB
	);
	CREATE INDEX IF NOT EXISTS request_message ON requests(message_id);
	CREATE TABLE IF NOT EXISTS uploads (
		message_id TEXT PRIMARY KEY, path TEXT UNIQUE NOT NULL, digest BLOB NOT NULL,
		size INTEGER NOT NULL, deleted INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS released_uploads ON uploads(message_id) WHERE deleted=1;`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (s *Server) requestKey(value string) ([]byte, error) {
	raw, err := s.core.GetMe()
	var identity struct {
		Key string `json:"peer_key"`
		ID  string `json:"id"`
	}
	if err != nil || json.Unmarshal(raw, &identity) != nil || identity.ID == "" {
		return nil, errors.New("cannot establish bot identity")
	}
	key := sha256.Sum256([]byte(identity.ID + "\x00" + identity.Key + "\x00" + value))
	return key[:], nil
}

// Multipart boundaries and random local paths must not affect duplicate detection.
func fingerprint(body sendMessageRequest, file *upload) []byte {
	input := struct {
		sendMessageRequest
		Filename string
		Digest   []byte
	}{sendMessageRequest: body}
	if file != nil {
		input.Filename, input.Digest = filepath.Base(file.path), file.digest
	}
	data, _ := json.Marshal(input)
	hash := sha256.Sum256(data)
	return hash[:]
}

// Reserve before crossing the ABI. If the process dies after the core commits,
// retain an unresolved key instead of blindly sending a second message.
func (s *Server) reserve(w http.ResponseWriter, key, fingerprint []byte) bool {
	row, err := s.journal.Exec("INSERT INTO requests(key_hash, body_hash) VALUES(?, ?) ON CONFLICT DO NOTHING", key, fingerprint)
	if err == nil {
		var n int64
		if n, err = row.RowsAffected(); err == nil && n == 1 {
			return true
		}
	}
	var same bool
	var response []byte
	var id sql.NullString
	if err == nil {
		err = s.journal.QueryRow("SELECT body_hash = ?, message_id, response FROM requests WHERE key_hash = ?", fingerprint, key).Scan(&same, &id, &response)
	}
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "idempotency journal unavailable")
	case !same:
		writeError(w, http.StatusConflict, "Idempotency-Key already used for a different request")
	case !id.Valid:
		writeError(w, http.StatusConflict, "request pending or outcome unknown; check message history")
	case response == nil:
		writeError(w, http.StatusGone, "the original message was deleted")
	default:
		w.Header().Set("Idempotency-Replayed", "true")
		writeJSON(w, http.StatusOK, response)
	}
	return false
}

func (s *Server) recordSend(key []byte, file *upload, result json.RawMessage) error {
	var accepted struct {
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(result, &accepted) != nil || accepted.MessageID == "" {
		return errors.New("missing message ID")
	}
	tx, err := s.journal.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if file != nil {
		rel, err := filepath.Rel(s.uploadDir, file.path)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO uploads (message_id, path, digest, size) VALUES (?,?,?,?)", accepted.MessageID, rel, file.digest, file.size); err != nil {
			return err
		}
	}
	if key != nil {
		if _, err := tx.Exec("UPDATE requests SET message_id = ?, response = ? WHERE key_hash = ?", accepted.MessageID, []byte(result), key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Bot API v1 status acknowledges local persistence. A saved failed attempt
// has a retryable ID, but must never be mistaken for a queued delivery.
func sendReceipt(raw json.RawMessage) json.RawMessage {
	var receipt struct {
		Status  string `json:"status"`
		ID      string `json:"message_id"`
		Message struct {
			Reason string `json:"send_error"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.ID == "" ||
		receipt.Message.Reason == "" || (receipt.Status != "failed" && receipt.Status != "ok") {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	fields["status"] = json.RawMessage(`"ok"`)
	fields["queued"] = json.RawMessage("false")
	fields["send_error"], _ = json.Marshal(receipt.Message.Reason)
	result, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return result
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, body sendMessageRequest, file *upload) {
	// Before submission an upload is just a private staging copy. Remove it
	// on every rejected or replayed request.
	keep := false
	if file != nil {
		defer func() {
			if !keep {
				file.discard()
			}
		}()
	}
	var key []byte
	if values := r.Header.Values("Idempotency-Key"); len(values) > 0 {
		if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 ||
			strings.IndexFunc(values[0], func(c rune) bool { return c < '!' || c > '~' || c == ',' }) >= 0 {
			writeError(w, http.StatusBadRequest, "invalid Idempotency-Key")
			return
		}
		var err error
		key, err = s.requestKey(values[0])
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
		// Concurrent retries on this instance wait for the original result.
		lock := &s.sendLocks[key[0]%byte(len(s.sendLocks))]
		lock.Lock()
		defer lock.Unlock()
		if !s.reserve(w, key, fingerprint(body, file)) {
			return
		}
	}
	var paths []string
	if file != nil {
		paths = []string{file.path}
	}
	// A consumer can delete a failure as soon as it appears in /updates,
	// before this POST returns. Finish recording its ownership first.
	tracked := file != nil || key != nil
	if tracked {
		s.uploadsMu.RLock()
	}
	result, err := s.core.SendWithOptions(body.ChatID, body.Text, paths, body.TTLSeconds, body.MessageOptions)
	if err == nil {
		result = sendReceipt(result)
	}
	if tracked {
		if err == nil && s.recordSend(key, file, result) != nil {
			// Returning a failed POST after acceptance invites duplicate sends.
			w.Header().Set("Huginn-Journal", "incomplete")
			s.logger.Warn("message accepted but upload journal could not be finalized")
		}
		s.uploadsMu.RUnlock()
	}
	if err != nil {
		// The native send contract returns an error before local acceptance.
		s.respondNative(w, nil, err)
		return
	}
	keep = true
	s.respondNative(w, result, nil)
}
