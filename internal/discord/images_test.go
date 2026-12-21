// SPDX-License-Identifier: AGPL-3.0-only
package discord

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pakka/internal/agy"
	"pakka/internal/helpforum"
	"pakka/internal/tickets"
)

func makePNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{G: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeGIFBytes(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.White, color.RGBA{B: 255, A: 255}}
	img := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
	img.SetColorIndex(1, 1, 1)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type recordingImageModel struct {
	mu      sync.Mutex
	replies []agy.Message
	calls   int
	msgs    [][]agy.Message
}

func (m *recordingImageModel) Complete(_ context.Context, messages []agy.Message, _ []agy.Tool) (agy.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := m.calls
	m.calls++
	cp := make([]agy.Message, len(messages))
	copy(cp, messages)
	m.msgs = append(m.msgs, cp)
	if idx < len(m.replies) {
		return m.replies[idx], nil
	}
	return agy.Message{Role: agy.RoleAssistant, Content: `{"action":"ignore","valid":false,"reply":""}`}, nil
}

func (m *recordingImageModel) lastUserImages() []agy.Image {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.msgs) == 0 {
		return nil
	}
	last := m.msgs[len(m.msgs)-1]
	for i := len(last) - 1; i >= 0; i-- {
		if last[i].Role == agy.RoleUser {
			return last[i].Images
		}
	}
	return nil
}

func TestIsAllowedDiscordAttachmentURL(t *testing.T) {
	good := []string{
		"https://cdn.discordapp.com/attachments/1/2/error.png",
		"https://media.discordapp.net/attachments/1/2/error.png?ex=1&is=2&hm=3",
	}
	for _, u := range good {
		if !isAllowedDiscordAttachmentURL(u) {
			t.Errorf("expected allowed URL: %q", u)
		}
	}
	bad := []string{
		"",
		"http://cdn.discordapp.com/attachments/1/2/error.png",
		"https://cdn.discordapp.com/",
		"https://cdn.discordapp.com:8443/attachments/1/2/error.png",
		"https://cdn.discordapp.com@evil.example/error.png",
		"https://evil.example/cdn.discordapp.com/error.png",
		"https://127.0.0.1/error.png",
	}
	for _, u := range bad {
		if isAllowedDiscordAttachmentURL(u) {
			t.Errorf("expected rejected URL: %q", u)
		}
	}
}

func TestDiscordImageFetcherDownloadsValidatesAndCaps(t *testing.T) {
	pngBytes := makePNGBytes(t)
	gifBytes := makeGIFBytes(t)

	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(pngBytes)
	}))
	defer evil.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png", "/ok2.png", "/ok3.png", "/ok4.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
		case "/anim.gif":
			w.Header().Set("Content-Type", "image/gif")
			w.Write(gifBytes)
		case "/fake.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("<svg>not a png</svg>"))
		case "/redirect-evil.png":
			http.Redirect(w, r, evil.URL+"/ok.png", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetcher := NewDiscordImageFetcher(slog.New(slog.NewTextHandler(io.Discard, nil)))
	fetcher.urlAllowed = func(raw string) bool {
		return strings.HasPrefix(raw, srv.URL+"/")
	}

	got := fetcher.DownloadImages(context.Background(), []AttachmentInfo{
		{Filename: "ok.png", URL: srv.URL + "/ok.png", ContentType: "image/png", Size: len(pngBytes)},
		{Filename: "dup.png", URL: srv.URL + "/ok.png", ContentType: "image/png", Size: len(pngBytes)},
		{Filename: "anim.gif", URL: srv.URL + "/anim.gif", ContentType: "image/gif", Size: len(gifBytes)},
		{Filename: "notes.txt", URL: srv.URL + "/ok.png", ContentType: "text/plain", Size: 100},
		{Filename: "vector.svg", URL: srv.URL + "/fake.png", ContentType: "image/svg+xml", Size: 100},
		{Filename: "fake.png", URL: srv.URL + "/fake.png", ContentType: "image/png", Size: 20},
		{Filename: "evil.png", URL: evil.URL + "/ok.png", ContentType: "image/png", Size: len(pngBytes)},
		{Filename: "redir.png", URL: srv.URL + "/redirect-evil.png", ContentType: "image/png", Size: len(pngBytes)},
		{Filename: "huge.png", URL: srv.URL + "/ok2.png", ContentType: "image/png", Size: agy.MaxImageBytes + 1},
		{Filename: "ok2.png", URL: srv.URL + "/ok2.png", ContentType: "image/png", Size: len(pngBytes)},
		{Filename: "ok3.png", URL: srv.URL + "/ok3.png", ContentType: "image/png", Size: len(pngBytes)},
		{Filename: "ok4.png", URL: srv.URL + "/ok4.png", ContentType: "image/png", Size: len(pngBytes)},
	})

	if len(got) != agy.MaxImagesPerCall {
		t.Fatalf("expected %d valid images (capped), got %d", agy.MaxImagesPerCall, len(got))
	}
	if got[0].Name != "ok.png" || got[0].MIMEType != "image/png" {
		t.Fatalf("unexpected image[0]: %+v", got[0])
	}
	// GIF should have been normalized to PNG.
	if got[1].Name != "anim.gif" || got[1].MIMEType != "image/png" {
		t.Fatalf("expected GIF normalized to PNG, got %+v", got[1])
	}
}

func TestTriageImageOnlyAndFollowupContext(t *testing.T) {
	pngBytes := makePNGBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes)
	}))
	defer srv.Close()

	fetcher := NewDiscordImageFetcher(slog.New(slog.NewTextHandler(io.Discard, nil)))
	fetcher.urlAllowed = func(raw string) bool { return strings.HasPrefix(raw, srv.URL+"/") }

	model := &recordingImageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"That screenshot shows error 2124-4007 — update Switch Patcher and reboot."}`},
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"I checked the screenshot you replied to: set OpenPak as active in Switch Patcher."}`},
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"Saw your recent screenshot and question together."}`},
		},
	}
	rep := &fetchingTriageReplier{
		msgAtts: map[string][]AttachmentInfo{
			"help-ch/m-prev": {{Filename: "replied.png", URL: srv.URL + "/replied.png", ContentType: "image/png", Size: len(pngBytes)}},
		},
	}
	tm := NewTriageMonitor(TriageOptions{
		Model:        model,
		HelpChannel:  "help-ch",
		BugChannel:   "bug-ch",
		Replier:      rep,
		ImageFetcher: fetcher,
		Cooldown:     time.Minute,
	})

	// 1. Image-only message (empty text!) must pass shouldTriageContent and be viewed.
	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:  "u1",
		GuildID:   "g1",
		ChannelID: "help-ch",
		MessageID: "m1",
		Content:   "",
		Attachments: []AttachmentInfo{
			{Filename: "switch_err.png", URL: srv.URL + "/switch_err.png", ContentType: "image/png", Size: len(pngBytes)},
		},
	})
	if !replied || out.Action != "valid_help" {
		t.Fatalf("expected image-only triage reply, got out=%+v replied=%v", out, replied)
	}
	imgs := model.lastUserImages()
	if len(imgs) != 1 || imgs[0].Name != "switch_err.png" {
		t.Fatalf("expected 1 downloaded image passed to model, got %+v", imgs)
	}

	// 2. Direct @Pakka mention replying to another message's screenshot fetches that image.
	out2, replied2 := tm.Process(context.Background(), Incoming{
		AuthorID:         "u2",
		GuildID:          "g1",
		ChannelID:        "help-ch",
		MessageID:        "m2",
		ReplyToMessageID: "m-prev",
		DirectMention:    true,
		Content:          "",
	})
	if !replied2 || out2.Action != "valid_help" {
		t.Fatalf("expected reply-to-screenshot mention to be triaged, got out=%+v replied=%v", out2, replied2)
	}
	imgs2 := model.lastUserImages()
	if len(imgs2) != 1 || imgs2[0].Name != "replied.png" {
		t.Fatalf("expected replied-to image fetched, got %+v", imgs2)
	}

	// 3. Same-author recent screenshot recorded in history (without a Pakka reply
	// in between) is attached when the author follows up with a text question.
	tm.mu.Lock()
	tm.appendHistoryLocked("bug-ch", Incoming{
		AuthorID:  "u3",
		ChannelID: "bug-ch",
		MessageID: "m-shot",
		Attachments: []AttachmentInfo{
			{Filename: "recent_bug.png", URL: srv.URL + "/recent_bug.png", ContentType: "image/png", Size: len(pngBytes)},
		},
	}, time.Now().Add(-15*time.Second))
	tm.mu.Unlock()
	out3, replied3 := tm.Process(context.Background(), Incoming{
		AuthorID:  "u3",
		GuildID:   "g1",
		ChannelID: "bug-ch",
		MessageID: "m-text",
		Content:   "Here is the crash I got in Harbor v0.3.17",
	})
	if !replied3 || out3.Action != "valid_help" {
		t.Fatalf("expected follow-up text to triage with recent image, got out=%+v replied=%v", out3, replied3)
	}
	imgs3 := model.lastUserImages()
	if len(imgs3) != 1 || imgs3[0].Name != "recent_bug.png" {
		t.Fatalf("expected recent same-author image attached, got %+v", imgs3)
	}

	// 4. Image-only message whose download fails (disallowed URL) skips LLM cleanly.
	callsBefore := model.calls
	out4, replied4 := tm.Process(context.Background(), Incoming{
		AuthorID:  "u4",
		GuildID:   "g1",
		ChannelID: "help-ch",
		MessageID: "m4",
		Content:   "",
		Attachments: []AttachmentInfo{
			{Filename: "bad.png", URL: "https://evil.example/bad.png", ContentType: "image/png", Size: 100},
		},
	})
	if replied4 || out4.Action != "ignore" || model.calls != callsBefore {
		t.Fatalf("expected unreadable image-only post ignored without LLM call, got out=%+v replied=%v calls=%d", out4, replied4, model.calls-callsBefore)
	}
}

func TestTriageWithImageBypassesZeroTokenFastPath(t *testing.T) {
	pngBytes := makePNGBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes)
	}))
	defer srv.Close()

	fetcher := NewDiscordImageFetcher(slog.New(slog.NewTextHandler(io.Discard, nil)))
	fetcher.urlAllowed = func(raw string) bool { return strings.HasPrefix(raw, srv.URL+"/") }

	hf, err := helpforum.New(helpforum.Options{})
	if err != nil {
		t.Fatal(err)
	}
	model := &recordingImageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"action":"valid_help","valid":true,"reply":"Inspected your screenshot for 2123-0011."}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:        model,
		HelpChannel:  "help-en",
		HelpForum:    hf,
		Replier:      rep,
		ImageFetcher: fetcher,
		Cooldown:     time.Minute,
	})

	out, replied := tm.Process(context.Background(), Incoming{
		AuthorID:  "u1",
		GuildID:   "g1",
		ChannelID: "help-en",
		MessageID: "m10",
		Content:   "I'm getting error 2123-0011 on Switch, here is my screenshot",
		Attachments: []AttachmentInfo{
			{Filename: "2123.png", URL: srv.URL + "/2123.png", ContentType: "image/png", Size: len(pngBytes)},
		},
	})
	if !replied || out.Action != "valid_help" || model.calls != 1 {
		t.Fatalf("expected image message to go to model (bypass fast path), got calls=%d out=%+v", model.calls, out)
	}
	if imgs := model.lastUserImages(); len(imgs) != 1 || imgs[0].Name != "2123.png" {
		t.Fatalf("expected screenshot passed to model, got %+v", imgs)
	}
}

func TestTicketTriageAndDraftIncludePublicImagesOnly(t *testing.T) {
	pngBytes := makePNGBytes(t)
	model := &recordingImageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: `{"verdict":"bug","valid":true,"staff_summary":"Screenshot shows 500 error","analysis":"Visible in attached PNG","suggested_reply":"We see the 500 error in your screenshot."}`},
		},
	}
	rep := &fakeTriageReplier{}
	tm := NewTriageMonitor(TriageOptions{
		Model:          model,
		TicketsEnabled: true,
		Replier:        rep,
	})

	img, err := agy.PrepareImage("ticket_err.png", "image/png", pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	out, posted := tm.ProcessTicket(context.Background(), TicketTriageInput{
		TicketID:       77,
		Subject:        "Crash screenshot",
		Category:       "switch",
		Source:         "web",
		Body:           "See screenshot",
		AttachmentName: "ticket_err.png",
		Images:         []agy.Image{img},
		ThreadID:       "th-77",
	})
	if !posted || out.Verdict != "bug" {
		t.Fatalf("unexpected ticket triage outcome: %+v posted=%v", out, posted)
	}
	if imgs := model.lastUserImages(); len(imgs) != 1 || imgs[0].Name != "ticket_err.png" {
		t.Fatalf("expected ticket image passed to model, got %+v", imgs)
	}

	// Verify collectTicketPublicImages skips internal staff note attachments.
	store := &fakeTicketImageStore{
		files: map[int64]tickets.Upload{
			1: {Name: "public.png", ContentType: "image/png", Data: pngBytes},
			2: {Name: "internal.png", ContentType: "image/png", Data: pngBytes},
		},
	}
	tb := NewTicketBridge(TicketBridgeOptions{Store: store, ForumChannel: "forum-1"})
	gotImgs := tb.collectTicketPublicImages(context.Background(), 77, []*tickets.Message{
		{ID: 1, Internal: false, AttachmentName: "public.png", AttachmentType: "image/png", AttachmentSize: int64(len(pngBytes))},
		{ID: 2, Internal: true, AttachmentName: "internal.png", AttachmentType: "image/png", AttachmentSize: int64(len(pngBytes))},
	})
	if len(gotImgs) != 1 || gotImgs[0].Name != "public.png" {
		t.Fatalf("expected only public ticket image collected, got %+v", gotImgs)
	}
}

type fakeTicketImageStore struct {
	tickets.Store
	files map[int64]tickets.Upload
}

func (s *fakeTicketImageStore) FetchAttachment(_ context.Context, _ int64, messageID int64) (tickets.Upload, error) {
	return s.files[messageID], nil
}

func TestBotMentionAgentDownloadsAndViewsImages(t *testing.T) {
	pngBytes := makePNGBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes)
	}))
	defer srv.Close()

	fetcher := NewDiscordImageFetcher(slog.New(slog.NewTextHandler(io.Discard, nil)))
	fetcher.urlAllowed = func(raw string) bool { return strings.HasPrefix(raw, srv.URL+"/") }

	model := &recordingImageModel{
		replies: []agy.Message{
			{Role: agy.RoleAssistant, Content: "That screenshot shows a DNS timeout."},
			{Role: agy.RoleAssistant, Content: "Checked the replied screenshot too."},
		},
	}
	b := testBot()
	b.ownerLookup = func(string) (string, error) { return "u1", nil }
	b.ownID = "999"
	b.model = model
	b.imageFetcher = fetcher
	b.msgAttFetcher = func(channelID, messageID string) ([]AttachmentInfo, error) {
		if messageID == "orig-msg" {
			return []AttachmentInfo{{Filename: "orig.png", URL: srv.URL + "/orig.png", ContentType: "image/png", Size: len(pngBytes)}}, nil
		}
		return nil, nil
	}

	// 1. Bare @pakka with attached image invokes the agent (not usage).
	in1 := incoming("<@999>")
	in1.Attachments = []AttachmentInfo{{Filename: "screen.png", URL: srv.URL + "/screen.png", ContentType: "image/png", Size: len(pngBytes)}}
	posts := handle(t, b, in1)
	if len(posts) != 1 || !strings.Contains(posts[0], "DNS timeout") {
		t.Fatalf("expected agent reply for image-only mention, got %v", posts)
	}
	if imgs := model.lastUserImages(); len(imgs) != 1 || imgs[0].Name != "screen.png" {
		t.Fatalf("expected mention image passed to agent, got %+v", imgs)
	}

	// 2. @pakka replying to a message containing an image downloads that image.
	in2 := incoming("<@999> what does this show?")
	in2.ReplyToMessageID = "orig-msg"
	in2.ReplyToAuthorID = "other-user"
	posts2 := handle(t, b, in2)
	if len(posts2) != 1 || !strings.Contains(posts2[0], "replied screenshot") {
		t.Fatalf("expected agent reply for replied image, got %v", posts2)
	}
	if imgs := model.lastUserImages(); len(imgs) != 1 || imgs[0].Name != "orig.png" {
		t.Fatalf("expected replied-to image passed to agent, got %+v", imgs)
	}

	// 3. Bare @pakka with no image and no reply still returns usage.
	posts3 := handle(t, b, incoming("<@999>"))
	if len(posts3) != 1 || !strings.Contains(posts3[0], "!pakka") {
		t.Fatalf("expected usage for bare mention without images, got %v", posts3)
	}
}

func TestImageFailureOmitsURL(t *testing.T) {
	var buf bytes.Buffer
	f := NewDiscordImageFetcher(slog.New(slog.NewTextHandler(&buf, nil)))
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	f.urlAllowed = func(string) bool { return true }
	f.DownloadImages(context.Background(), []AttachmentInfo{{URL: srv.URL + "/image.png?signature=private", Filename: "private.png"}})
	if buf.Len() == 0 || strings.Contains(buf.String(), "private") {
		t.Fatal("unsafe or missing failure log")
	}
}
