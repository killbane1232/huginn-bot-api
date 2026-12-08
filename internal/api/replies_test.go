package api

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReplyParametersForTextAndFiles(t *testing.T) {
	for _, raw := range []string{`{"message_id":"original"}`, `null`, `{}`, `{"message_id":""}`, `{"message_id":"  "}`, `{"message_id":123}`, `{"message_id":"m","unknown":true}`, `[]`, `{"message_id":"m"} {}`} {
		for _, withFile := range []bool{false, true} {
			for _, withKeyboard := range []bool{false, true} {
				client := &fakeCore{}
				var request *http.Request
				markup := `{"inline_keyboard":[[{"text":"OK","callback_data":"ok"}]]}`
				if withFile {
					var body bytes.Buffer
					writer := multipart.NewWriter(&body)
					_ = writer.WriteField("chat_id", "peer:signature")
					_ = writer.WriteField("reply_parameters", raw)
					if withKeyboard {
						_ = writer.WriteField("reply_markup", markup)
					}
					file, err := writer.CreateFormFile("file", "reply.txt")
					if err != nil {
						t.Fatal(err)
					}
					_, _ = file.Write([]byte("attachment"))
					_ = writer.Close()
					request = httptest.NewRequest(http.MethodPost, "/api/v1/files", &body)
					request.Header.Set("Content-Type", writer.FormDataContentType())
				} else {
					keyboardField := ""
					if withKeyboard {
						keyboardField = `,"reply_markup":` + markup
					}
					request = httptest.NewRequest(http.MethodPost, "/api/v1/messages", strings.NewReader(`{"chat_id":"peer:signature","text":"reply","reply_parameters":`+raw+keyboardField+`}`))
				}
				response := httptest.NewRecorder()
				newTestServer(t, client).ServeHTTP(response, authorized(request))
				valid := raw == `{"message_id":"original"}` || raw == `null`
				want := http.StatusBadRequest
				if valid {
					want = http.StatusOK
				}
				if response.Code != want {
					t.Fatalf("file=%v keyboard=%v reply=%s: %d %s", withFile, withKeyboard, raw, response.Code, response.Body.String())
				}
				if !valid {
					if client.messageChat != "" || client.filePath != "" {
						t.Fatal("invalid reply reached core")
					}
					continue
				}
				if raw != `null` && (client.reply == nil || client.reply.MessageID != "original") {
					t.Fatal("reply reference lost")
				}
				if withKeyboard && client.markup == nil {
					t.Fatal("keyboard lost alongside reply")
				}
				if withFile && client.filePath == "" {
					t.Fatal("attachment lost alongside reply")
				}
			}
		}
	}
}
