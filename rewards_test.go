package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"pakka/internal/config"
	"strings"
	"testing"
)

func TestRewardsCommand(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-Admin-Actor") != "actor" || r.Header.Get("X-Admin-Key") != "secret" {
			t.Error("wrong credentials")
		}
		if r.Method == "GET" && r.URL.Path == "/internal/v1/admin/metrics" {
			w.Write([]byte("{}"))
			return
		}
		if r.Method != "PUT" || r.URL.Path != "/internal/v1/admin/missions/race" {
			t.Error(r.Method, r.URL)
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	cfg := config.Config{RewardsURL: srv.URL, RewardsAdminKey: "secret"}
	run := func(body string, args ...string) error {
		return rewardsCommand(context.Background(), cfg, args, strings.NewReader(body), &strings.Builder{})
	}
	if err := run("", "metrics", "actor"); err != nil {
		t.Fatal(err)
	}
	def := `{"title":"Race","metric":"race","kind":"daily","target":1,"reward_points":1,"active":true,"auto_claim":true}`
	if err := run(def, "missions", "actor", "race"); err != nil {
		t.Fatal(err)
	}
	if run("{}", "missions", "actor", "race") == nil || run(def, "missions", "actor", "..") == nil || run(def, "accounts", "actor") == nil || calls != 2 {
		t.Fatal("unexpected admin write")
	}
}
