package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/killbane1232/huginn-bot-api/internal/core"
)

type upload struct {
	path   string
	digest []byte
	size   int64
}

func (u upload) discard() {
	_ = os.Remove(u.path)
	_ = os.Remove(filepath.Dir(u.path)) // Only remove an empty directory.
}

func (s *Server) sendFile(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > maxUploadBody {
		writeBodyError(w, &http.MaxBytesError{Limit: maxUploadBody}, maxUploadBody)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) || errors.Is(err, multipart.ErrMessageTooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("multipart request exceeds limits (request %d bytes, file %d bytes)", maxUploadBody, maxFileBytes))
		} else {
			writeError(w, http.StatusBadRequest, "invalid multipart request")
		}
		return
	}
	defer r.MultipartForm.RemoveAll()
	// Also cap an unknown-length request with data after the final boundary.
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		writeBodyError(w, err, maxUploadBody)
		return
	}
	form := r.MultipartForm
	if len(form.File) != 1 || len(form.File["file"]) != 1 {
		writeError(w, http.StatusBadRequest, "exactly one file is required")
		return
	}
	header := form.File["file"][0]
	if header.Size > maxFileBytes {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("file exceeds %d bytes", maxFileBytes))
		return
	}
	// The native core uses the basename on initial send and on manual retry.
	// Use a private random directory for uniqueness, never a service filename.
	name := filepath.Base(strings.ReplaceAll(header.Filename, "\\", "/"))
	if !core.ValidID(name) || name == "." || !filepath.IsLocal(name) || len(name) > 255 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		writeError(w, http.StatusBadRequest, "invalid file name")
		return
	}
	body := sendMessageRequest{ChatID: r.FormValue("chat_id"), Text: r.FormValue("caption")}
	if !core.ValidID(body.ChatID) {
		writeError(w, http.StatusBadRequest, "chat_id is required")
		return
	}
	ttl, err := formInt(r, "ttl_seconds", 0)
	if err != nil || !core.ValidTTL(ttl) {
		writeError(w, http.StatusBadRequest, "ttl_seconds must be between 0 and 2147483647")
		return
	}
	body.TTLSeconds = ttl
	for field, dst := range map[string]any{"reply_markup": &body.ReplyMarkup, "reply_parameters": &body.ReplyParameters} {
		if raw := r.FormValue(field); raw != "" {
			decoder := json.NewDecoder(strings.NewReader(raw))
			decoder.DisallowUnknownFields()
			if decoder.Decode(dst) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) {
				writeError(w, http.StatusBadRequest, "invalid "+field)
				return
			}
		}
	}
	if err := body.ReplyMarkup.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := body.ReplyParameters.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	file, err := s.storeUpload(header, name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to store upload")
		return
	}
	s.send(w, r, body, file)
}

func (s *Server) storeUpload(header *multipart.FileHeader, name string) (*upload, error) {
	source, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer source.Close()
	dir, err := os.MkdirTemp(s.uploadDir, "upload-")
	if err != nil {
		return nil, err
	}
	u := &upload{path: filepath.Join(dir, name)}
	target, err := os.OpenFile(u.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0640)
	if err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	h := sha256.New()
	u.size, err = io.Copy(io.MultiWriter(target, h), source)
	if err == nil {
		err = target.Sync()
	}
	if closeErr := target.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		u.discard()
		return nil, err
	}
	u.digest = h.Sum(nil)
	return u, nil
}

// A successful core deletion is the only way a tracked upload becomes
// reclaimable. Never infer ownership from a filename or the age of an upload.
func (s *Server) releaseUpload(messageID string) {
	s.uploadsMu.Lock()
	defer s.uploadsMu.Unlock()
	tx, err := s.journal.Begin()
	if err == nil {
		defer tx.Rollback()
		_, err = tx.Exec("UPDATE requests SET response=NULL WHERE message_id=?", messageID)
		if err == nil {
			_, err = tx.Exec("UPDATE uploads SET deleted=1 WHERE message_id=?", messageID)
		}
		if err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		s.logger.Warn("message deleted but upload journal could not be updated")
		return
	}
	stats, err := s.sweepUploads(messageID, true)
	if err != nil || stats.Skipped > 0 {
		s.logger.Warn("message deleted but upload cleanup is pending")
	}
}

type cleanupStats struct {
	Files         int   `json:"files"`
	Bytes         int64 `json:"bytes"`
	Skipped       int   `json:"skipped"`
	RetainedFiles int   `json:"retained_files"`
	RetainedBytes int64 `json:"retained_bytes"`
}

func (s *Server) cleanupUploads(w http.ResponseWriter, r *http.Request) {
	s.uploadsMu.Lock()
	defer s.uploadsMu.Unlock()
	id := r.URL.Query().Get("message_id")
	if id != "" && !core.ValidID(id) {
		writeError(w, http.StatusBadRequest, "invalid message_id")
		return
	}
	stats, err := s.sweepUploads(id, r.Method == http.MethodPost)
	if err == nil {
		err = s.journal.QueryRow("SELECT count(*), coalesce(sum(size),0) FROM uploads WHERE deleted=0 AND (?='' OR message_id=?)", id, id).Scan(&stats.RetainedFiles, &stats.RetainedBytes)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "upload cleanup failed")
		return
	}
	body, _ := json.Marshal(stats)
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) sweepUploads(messageID string, remove bool) (cleanupStats, error) {
	var stats cleanupStats
	rows, err := s.journal.Query("SELECT path,digest,size FROM uploads WHERE deleted=1 AND (?='' OR message_id=?)", messageID, messageID)
	if err != nil {
		return stats, err
	}
	var files []upload
	for rows.Next() {
		var u upload
		if err := rows.Scan(&u.path, &u.digest, &u.size); err != nil {
			rows.Close()
			return stats, err
		}
		files = append(files, u)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(files) == 0 {
		return stats, err
	}
	root, err := os.OpenRoot(s.uploadDir)
	if err != nil {
		return stats, err
	}
	defer root.Close()
	for _, file := range files {
		if !file.reclaim(root, remove) {
			stats.Skipped++
			continue
		}
		if remove {
			if _, err := s.journal.Exec("DELETE FROM uploads WHERE path=? AND deleted=1", file.path); err != nil {
				return stats, err
			}
		}
		stats.Files++
		stats.Bytes += file.size
	}
	return stats, nil
}

func (u upload) reclaim(root *os.Root, remove bool) bool {
	dir, name := filepath.Split(u.path)
	dir = filepath.Clean(dir)
	if !strings.HasPrefix(dir, "upload-") || filepath.Base(dir) != dir || name == "" {
		return false
	}
	info, err := root.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	private, err := root.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer private.Close()
	info, err = private.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != u.size {
		return false
	}
	source, err := private.Open(name)
	if err != nil {
		return false
	}
	hash := sha256.New()
	_, err = io.Copy(hash, source)
	source.Close()
	if err != nil || !bytes.Equal(hash.Sum(nil), u.digest) {
		return false
	}
	if remove {
		if err := private.Remove(name); err != nil {
			return false
		}
		_ = root.Remove(dir)
	}
	return true
}
