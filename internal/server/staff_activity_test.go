package server

import (
	"net/http/httptest"
	"pakka/internal/config"
	"pakka/internal/discord"
	"pakka/internal/store"
	"testing"
)

func TestStaffActivityAuth(t *testing.T) {
	s := testServer(nil)
	s.staffFeed, _ = discord.NewStaffFeed(store.MustFiles(t.TempDir()), config.Config{})
	for _, tc := range []struct {
		key, auth string
		code      int
	}{{"", "Bearer ", 401}, {"key", "", 401}, {"key", "Bearer wrong", 401}, {"key", "Bearer key", 200}} {
		s.ticketsIngestKey = tc.key
		req := httptest.NewRequest("GET", "/v1/staff/activity", nil)
		req.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != tc.code || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal(w.Code)
		}
	}
}
