package server

import (
	"net/http/httptest"
	"pakka/internal/agy"
	"strings"
	"testing"
)

func TestPrivateChannelDraft(t *testing.T) {
	s := testServer(nil)
	s.ticketsIngestKey = "key"
	m := &stubModel{replies: []agy.Message{{Content: "Olá! test@example.org"}}}
	s.channelModel = m
	for _, tc := range []struct {
		key, body string
		code      int
	}{{"bad", `{"target":"olá"}`, 401}, {"key", `{}`, 400}, {"key", `{"target":"olá","context":["oi"]}`, 200}} {
		r := httptest.NewRequest("POST", "/v1/community/draft", strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != tc.code || strings.Contains(w.Body.String(), "example.org") || tc.code == 200 && !strings.Contains(w.Body.String(), "Olá") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}
