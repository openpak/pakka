// SPDX-License-Identifier: AGPL-3.0-only
package publisher

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// Run only against the isolated disposable Fluxer Unix-socket fixture.
func TestFluxerLabUpdates(t *testing.T) {
	dir := os.Getenv("PAKKA_TEST_FLUXER_DIR")
	if dir == "" {
		t.Skip("no disposable Fluxer fixture")
	}
	read := func(name string) []byte {
		b, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(read("tls.crt")) {
		t.Fatal("lab certificate")
	}
	var bot []string
	if json.Unmarshal(read("runtime/calendar-lab.json"), &bot) != nil || len(bot) < 2 {
		t.Fatal("lab bot")
	}
	channel := string(read("runtime/lab-updates"))
	state := t.TempDir()
	start := func() *Fluxer {
		f, e := fluxService(t, state).NewFluxer(func(k string) string {
			return map[string]string{"PAKKA_FLUXER_ORIGIN": "https://127.0.0.1:18443", "PAKKA_FLUXER_UPDATES_CHANNEL": channel, "PAKKA_FLUXER_BOT_TOKEN": bot[0]}[k]
		}, "1")
		if e != nil {
			t.Fatal(e)
		}
		f.client.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(dir, "runtime/web.sock"))
		}}
		return f
	}
	f := start()
	ctx := t.Context()
	if err := f.Sync(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var message string
	check := func(stage, text, art string) {
		t.Helper()
		post := PublicAnnouncement{ID: 33, Text: text}
		if art != "" {
			post.Art = &AnnouncementArt{ID: art, Read: func(context.Context) ([]byte, string, error) {
				img := image.NewRGBA(image.Rect(0, 0, 320, 180))
				for y := range 180 {
					for x := range 320 {
						img.Set(x, y, color.RGBA{byte(x), byte(y), art[0], 255})
					}
				}
				var buf bytes.Buffer
				err := png.Encode(&buf, img)
				return buf.Bytes(), "png", err
			}}
		}
		if err := f.Sync(ctx, []PublicAnnouncement{post}); err != nil {
			t.Fatal(stage, err)
		}
		var receipts map[uint64]updateReceipt
		if err := f.receipts.Load(&receipts); err != nil {
			t.Fatal(err)
		}
		if message == "" {
			message = receipts[33].Message
		}
		var result struct {
			ID, Content string
			Attachments []struct{ Filename string }
			Author      struct{ ID string }
		}
		if err := f.request(ctx, "GET", "/messages/"+message, "", nil, &result); err != nil {
			t.Fatal(stage, err)
		}
		if result.Author.ID != bot[1] || result.ID != message || result.Content != text || receipts[33].Art != art || len(result.Attachments) != map[bool]int{true: 1}[art != ""] {
			t.Fatalf("%s: unexpected delivery, attachments %d", stage, len(result.Attachments))
		}
		t.Log(stage, "verified")
	}
	check("create", "Lab announcement", "123")
	f = start()
	check("edit after restart", "Lab correction", "123")
	check("replace art", "Lab correction", "234")
	check("remove art", "Lab correction", "")
	check("add art", "Lab correction", "345")
}
