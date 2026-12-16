// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type coverTransport func(*http.Request) (*http.Response, error)

func (f coverTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestFluxerForumCovers(t *testing.T) {
	const art = "/static/art/titles/ds-tetris-ds.jpg?v=cb4fca06d7"
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 20, 20))); err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"game", "calendar", "wrong-parent", "wrong-owner", "wrong-game", "wrong-event", "existing", "killed", "bad-image", "redirect", "lost-response"} {
		t.Run(test, func(t *testing.T) {
			uploads, downloads := 0, 0
			killed := false
			d := fluxDesk{origin: "https://community.openpak.org", botID: "22", forum: "33", guild: "44", token: "test"}
			d.http = &http.Client{Transport: coverTransport(func(r *http.Request) (*http.Response, error) {
				response := func(text string, code int) *http.Response {
					return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(text)), Request: r}
				}
				if r.URL.Host == "openpak.org" {
					downloads++
					if r.Header.Get("Authorization") != "" || r.URL.RequestURI() != art {
						t.Fatal("unexpected public request")
					}
					if test == "bad-image" {
						return response("not a cover", 200), nil
					}
					if test == "redirect" {
						res := response("", 302)
						res.Header.Set("Location", "https://elsewhere.invalid")
						return res, nil
					}
					killed = test == "killed"
					return response(pic.String(), 200), nil
				}
				if r.URL.Host != "community.openpak.org" || r.Header.Get("Authorization") != "Bot test" {
					t.Fatal("unexpected request")
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/channels/55":
					parent := "33"
					if test == "wrong-parent" {
						parent = "32"
					}
					return response(`{"id":"55","guild_id":"44","parent_id":"`+parent+`","owner_id":"22","type":11}`, 200), nil
				case "GET /api/v1/channels/55/messages/55":
					owner := "22"
					if test == "wrong-owner" {
						owner = "12"
					}
					attachments := "[]"
					if test == "existing" || uploads > 0 {
						attachments = `[{"filename":"existing.jpg"}]`
					}
					return response(`{"id":"55","author":{"id":"`+owner+`","bot":true},"content":"OpenPak game · 71\n","embeds":[{"footer":{"text":"Event abc"}}],"attachments":`+attachments+`}`, 200), nil
				case "PATCH /api/v1/channels/55/messages/55":
					uploads++
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Fatal(err)
					}
					var payload map[string]any
					if json.Unmarshal([]byte(r.FormValue("payload_json")), &payload) != nil || len(payload) != 1 || payload["allowed_mentions"] == nil {
						t.Fatal("would replace starter fields")
					}
					f, h, err := r.FormFile("files[0]")
					if err != nil {
						t.Fatal(err)
					}
					defer f.Close()
					raw, _ := io.ReadAll(f)
					if !bytes.Equal(raw, pic.Bytes()) || h.Filename != "openpak-cover.png" || h.Header.Get("Content-Type") != "image/png" {
						t.Fatal("wrong media")
					}
					if test == "lost-response" {
						return response("", 502), nil
					}
					return response(`{"id":"55","attachments":[{"filename":"openpak-cover.png"}]}`, 200), nil
				}
				t.Fatal("unexpected route")
				return nil, nil
			})}
			prefix, footer := "OpenPak game · 71\n", ""
			switch test {
			case "calendar":
				prefix, footer = "", "Event abc"
			case "wrong-event":
				prefix, footer = "", "Event xxx"
			case "wrong-game":
				prefix = "OpenPak game · 7\n"
			}
			worker := newForumCovers("1")
			now := time.Now()
			run := func() error {
				return worker.attach(t.Context(), &d, func() bool { return killed }, now, "55", art, prefix, footer)
			}
			err := run()
			expectErr := strings.HasPrefix(test, "wrong") || test == "bad-image" || test == "redirect" || test == "lost-response"
			if (err != nil) != expectErr {
				t.Fatalf("error %v", err)
			}
			if worker.due("55", art, now) {
				t.Fatal("no backoff")
			}
			if test == "game" || test == "calendar" || test == "lost-response" {
				worker = newForumCovers("1")
				if err := run(); err != nil || uploads != 1 || downloads != 1 {
					t.Fatalf("restart %d %d %v", uploads, downloads, err)
				}
			} else if uploads != 0 {
				t.Fatal("unexpected upload")
			}
		})
	}
	for _, p := range []string{"https://example.org", art + "&x=1", art + "/..", "//openpak.org/x", "/static/art/titles/../x.jpg"} {
		if gameCover.MatchString(p) {
			t.Fatal(p)
		}
	}
	if newForumCovers("") != nil {
		t.Fatal("unexpected opt in")
	}
}
