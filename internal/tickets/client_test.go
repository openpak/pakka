package tickets

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientCreateMultipartAndFetchAttachment(t *testing.T) {
	var gotAuth, gotFile string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/tickets":
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				t.Errorf("want multipart, got %q", r.Header.Get("Content-Type"))
			}
			f, h, err := r.FormFile("attachment")
			if err != nil {
				t.Fatalf("FormFile: %v", err)
			}
			raw, _ := io.ReadAll(f)
			f.Close()
			gotFile = h.Filename + ":" + string(raw)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(CreateResult{
				Ticket: Ticket{ID: 9, AccountID: "discord:12345", Subject: r.FormValue("subject"), Category: r.FormValue("category"), Status: "open"},
				Linked: false,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/internal/tickets/9/attachments/1":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("crash-dump"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "secret-key")
	res, err := cli.Create(context.Background(), "12345", "toad", "Switch error", "switch", "details", &Upload{
		Name:        "err.txt",
		ContentType: "text/plain",
		Data:        []byte("2123-0011"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if gotAuth != "Bearer secret-key" || gotFile != "err.txt:2123-0011" {
		t.Fatalf("unexpected request: auth=%q file=%q", gotAuth, gotFile)
	}
	if res.Ticket.ID != 9 || res.Linked {
		t.Fatalf("unexpected result: %+v", res)
	}

	up, err := cli.FetchAttachment(context.Background(), 9, 1)
	if err != nil {
		t.Fatalf("FetchAttachment: %v", err)
	}
	if string(up.Data) != "crash-dump" {
		t.Fatalf("unexpected attachment: %q", string(up.Data))
	}
}
