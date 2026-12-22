// SPDX-License-Identifier: AGPL-3.0-only

package helpforum

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"pakka/internal/agy"
)

type fakeBackend struct {
	mu       sync.Mutex
	channels []string
	entries  map[string]map[string]RemoteEntry // key -> channel -> entry
	nextID   int64
	upserts  int
}

func newFakeBackend(channels ...string) *fakeBackend {
	if len(channels) == 0 {
		for _, l := range Languages {
			channels = append(channels, l.HelpChannel)
		}
	}
	return &fakeBackend{
		channels: channels,
		entries:  map[string]map[string]RemoteEntry{},
		nextID:   100,
	}
}

func (f *fakeBackend) List(_ context.Context, channel string, _ int) (ListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var list []RemoteEntry
	for _, byCh := range f.entries {
		for ch, e := range byCh {
			if channel != "" && ch != channel {
				continue
			}
			list = append(list, e)
		}
	}
	return ListResponse{Channels: append([]string(nil), f.channels...), Entries: list}, nil
}

func (f *fakeBackend) Upsert(_ context.Context, req UpsertRequest) (UpsertResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upserts++
	if f.entries[req.Key] == nil {
		f.entries[req.Key] = map[string]RemoteEntry{}
	}
	existing, ok := f.entries[req.Key][req.Channel]
	if ok {
		existing.Body = req.Body
		existing.Pinned = req.Pin
		f.entries[req.Key][req.Channel] = existing
		return UpsertResponse{ID: existing.ID, Channel: req.Channel, Key: req.Key, Created: false}, nil
	}
	f.nextID++
	e := RemoteEntry{
		ID:       f.nextID,
		Channel:  req.Channel,
		Key:      req.Key,
		Body:     req.Body,
		Pinned:   req.Pin,
		Official: true,
	}
	f.entries[req.Key][req.Channel] = e
	return UpsertResponse{ID: e.ID, Channel: req.Channel, Key: req.Key, Created: true}, nil
}

type fakeTranslator struct {
	calls int
	reply string
}

func (f *fakeTranslator) Complete(_ context.Context, _ []agy.Message, _ []agy.Tool) (agy.Message, error) {
	f.calls++
	return agy.Message{Role: agy.RoleAssistant, Content: f.reply}, nil
}

func TestCatalogIntegrityAndPlainLanguage(t *testing.T) {
	svc, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	cat := svc.Catalog()
	if len(cat) != 19 {
		t.Fatalf("expected 19 catalog entries (15 video guides + 4 core topics), got %d", len(cat))
	}
	videoCount := 0
	for _, e := range cat {
		if e.GuideSlug != "" {
			videoCount++
		}
		for _, l := range Languages {
			loc, ok := e.Locales[l.Code]
			if !ok {
				t.Fatalf("entry %s missing locale %s", e.Key, l.Code)
			}
			if strings.TrimSpace(loc.Title) == "" || len(loc.Steps) == 0 {
				t.Fatalf("entry %s [%s] empty title or steps", e.Key, l.Code)
			}
			body := svc.FormatCatalogPost(&e, l.Code)
			if bannedPlayerTermsRE.MatchString(body) {
				t.Fatalf("entry %s [%s] contains banned internal term: %s", e.Key, l.Code, bannedPlayerTermsRE.FindString(body))
			}
			if e.GuideSlug != "" {
				if !strings.Contains(body, "openpak://guides/"+e.GuideSlug) {
					t.Fatalf("entry %s [%s] missing openpak://guides deep link", e.Key, l.Code)
				}
				if !strings.Contains(body, "/videos/"+l.VideoLang+"/"+e.GuideSlug+".mp4") {
					t.Fatalf("entry %s [%s] missing MP4 video URL for videoLang=%s", e.Key, l.Code, l.VideoLang)
				}
			}
		}
	}
	if videoCount != 15 {
		t.Fatalf("expected 15 video guide entries, got %d", videoCount)
	}
}

func TestSyncIdempotentAcrossAll11Languages(t *testing.T) {
	fb := newFakeBackend()
	svc, err := New(Options{Backend: fb, AutoAdd: true})
	if err != nil {
		t.Fatal(err)
	}

	rep1, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := 19 * 11
	if rep1.Channels != 11 || rep1.Created != wantTotal || rep1.Updated != 0 || rep1.Errors != 0 {
		t.Fatalf("first sync unexpected: %+v (want created=%d)", rep1, wantTotal)
	}

	// Second sync must be 100% unchanged and do zero upserts!
	beforeUpserts := fb.upserts
	rep2, err := svc.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Created != 0 || rep2.Updated != 0 || rep2.Unchanged != wantTotal {
		t.Fatalf("second sync should be completely unchanged, got %+v", rep2)
	}
	if fb.upserts != beforeUpserts {
		t.Fatalf("expected 0 upserts on unchanged second sync, got %d", fb.upserts-beforeUpserts)
	}

	// Verify synced post IDs flow into zero-token Discord matches.
	m, ok := svc.Match("I keep getting error 2123-0011 on my Switch", "en")
	if !ok {
		t.Fatal("expected match for 2123-0011")
	}
	if m.PostID <= 0 || !strings.HasPrefix(m.AppForum, "openpak://post/help/") {
		t.Fatalf("expected deep post link after sync, got postID=%d link=%q", m.PostID, m.AppForum)
	}
	reply := m.FormatDiscordReply()
	if !strings.Contains(reply, DiscordVideo(m.GuideSlug)) || strings.Contains(reply, "openpak://") {
		t.Fatalf("unexpected Discord reply: %s", reply)
	}
}

func TestDiscordGuideCoverage(t *testing.T) {
	svc, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range svc.catalog {
		if e.GuideSlug == "" {
			continue
		}
		url := DiscordVideo(e.GuideSlug)
		if url == DiscordVideos || seen[url] {
			t.Errorf("missing or duplicate video thread for %s", e.GuideSlug)
		}
		seen[url] = true
		for _, l := range Languages {
			reply := svc.buildCatalogMatch(&e, l.Code).FormatDiscordReply()
			if !strings.Contains(reply, url) || strings.Contains(reply, "openpak://") || strings.Contains(reply, "/downloads") {
				t.Fatalf("bad Discord link %s", reply)
			}
		}
	}
	if DiscordVideo("unknown") != DiscordVideos || len(seen) != len(videoThreads) {
		t.Fatal("check help-videos thread mapping")
	}
}

func TestZeroTokenMatcherAndGuardrails(t *testing.T) {
	svc, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		content string
		lang    string
		wantKey string
		wantHit bool
	}{
		{"error 2123-0011 EN", "Help! Getting error 2123-0011 when signing in", "en", "guide-04-fix-2123-0011", true},
		{"error 2321-4992 PT", "Estou com erro 2321-4992 no Splatoon 3", "pt", "guide-07-fix-2321-4992", true},
		{"error 2618-0201 ES", "Me sale el error 2618-0201 intentando jugar", "es", "guide-08-fix-nat-type-f", true},
		{"error 2810-1224", "I get 2810-1224 trying to link my account", "en", "guide-05-link-account-2810-1224", true},
		{"error 2219-1028 ACNH", "Animal Crossing gives me 2219-1028 at the airport", "en", "topic-acnh-mtu-2219-1028", true},
		{"unknown package3 CNX", "Switch patcher says Unknown package3 on CNX pack", "pt", "guide-03-fix-unknown-package3", true},
		{"boot config changed", "Patcher shows Boot configuration changed existing file preserved", "en", "guide-06-fix-boot-config-changed", true},
		{"cloud saves prod.keys", "It says Save Data Cloud not set up after enabling OpenPak", "en", "guide-09-fix-cloud-saves-prodkeys", true},
		{"install switch patcher ES", "Como instalar Switch Patcher por primera vez?", "es", "guide-01-install-switch-patcher", true},
		{"black screen PT", "Meu Switch ficou com tela preta depois do OpenPak", "pt", "guide-11-uninstall-black-screen", true},
		{"Russian error 2123-0011 auto-detect", "Помогите, ошибка 2123-0011 на Switch", "", "guide-04-fix-2123-0011", true},
		{"already tried bypasses fast path", "I already tried the 2123-0011 fix and it's still not working", "en", "", false},
		{"PT follow-up bypasses fast path", "Já tentei corrigir o 2123-0011 mas não funcionou", "pt", "", false},
		{"thanks chatter ignored", "thanks!", "en", "", false},
		{"unrelated message ignored", "Anyone online to play Mario Kart tonight?", "en", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, ok := svc.Match(tc.content, tc.lang)
			if ok != tc.wantHit {
				t.Fatalf("Match(%q) hit=%v want=%v (got key=%q)", tc.content, ok, tc.wantHit, m.Key)
			}
			if ok && m.Key != tc.wantKey {
				t.Fatalf("Match(%q) key=%q want=%q", tc.content, m.Key, tc.wantKey)
			}
		})
	}

	// Russian auto-detected reply points to Russian #помощь forum and EN video fallback.
	ruMatch, ok := svc.Match("Помогите, ошибка 2123-0011 на Switch", "")
	if !ok || ruMatch.Lang != "ru" || ruMatch.Channel != "помощь" {
		t.Fatalf("expected Russian match in #помощь, got %+v", ruMatch)
	}
	if !strings.Contains(ruMatch.VideoURL, "/videos/en/04-fix-2123-0011.mp4") {
		t.Fatalf("expected EN video fallback for Russian, got %s", ruMatch.VideoURL)
	}
}

func TestPublishReportedProblemAllLanguagesAndReuse(t *testing.T) {
	fb := newFakeBackend()
	svc, err := New(Options{Backend: fb, AutoAdd: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}

	trMap := map[string]map[string]string{}
	for _, l := range Languages {
		if l.Code == "en" {
			continue
		}
		trMap[l.Code] = map[string]string{
			"title": "[" + l.Code + "] Fix Error 2124-9999 in Splatoon 2",
			"body":  "[" + l.Code + "] Reconnect to OpenPak and reboot your Switch.",
		}
	}
	trJSON, _ := json.Marshal(trMap)
	tr := &fakeTranslator{reply: string(trJSON)}

	pub, err := svc.PublishReportedProblem(context.Background(), ReportedProblem{
		Slug:     "splatoon-2-error-2124-9999",
		Tag:      "Switch",
		Title:    "Fix Error 2124-9999 in Splatoon 2",
		Body:     "Reconnect to OpenPak, confirm Splatoon 2 is updated, and reboot your Switch.",
		Keywords: []string{"2124-9999", "splatoon 2"},
	}, "pt", tr)
	if err != nil {
		t.Fatal(err)
	}
	if tr.calls != 1 {
		t.Fatalf("expected 1 batched translation call, got %d", tr.calls)
	}
	if pub.Created != 11 {
		t.Fatalf("expected 11 localized forum entries created, got %+v", pub)
	}
	if !strings.HasPrefix(pub.ChannelLink, "openpak://post/ajuda/") {
		t.Fatalf("expected Portuguese post deep link, got %q", pub.ChannelLink)
	}

	// Next user reporting 2124-9999 on Discord hits the zero-token fast path immediately!
	m, ok := svc.Match("Getting 2124-9999 in Splatoon 2!", "es")
	if !ok {
		t.Fatal("expected immediate zero-token match for newly published reported problem")
	}
	if m.Key != "reported-splatoon-2-error-2124-9999" || m.Channel != "ayuda" || m.PostID <= 0 {
		t.Fatalf("unexpected dynamic match: %+v", m)
	}

	// Banned internal terms must be rejected before publishing.
	if _, err := svc.PublishReportedProblem(context.Background(), ReportedProblem{
		Slug:  "bad-internal",
		Tag:   "Switch",
		Title: "NPLN switch-nexd timeout",
		Body:  "Check nx-baas logs.",
	}, "en", tr); err == nil {
		t.Fatal("expected error for banned internal terms")
	}
}

func TestHTTPClientListAndUpsert(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Publish-Key") != "pub-key" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/internal/community/help-entries" {
			_ = json.NewEncoder(w).Encode(ListResponse{
				Channels: []string{"help", "ajuda"},
				Entries:  []RemoteEntry{{ID: 7, Channel: "help", Key: "guide-04-fix-2123-0011", Body: "body", Pinned: true, Official: true}},
			})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/internal/community/help-entries" {
			var req UpsertRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(UpsertResponse{ID: 8, Channel: req.Channel, Key: req.Key, Created: true})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewHTTPClient(srv.URL, "pub-key")
	list, err := c.List(context.Background(), "", 200)
	if err != nil || len(list.Channels) != 2 || len(list.Entries) != 1 {
		t.Fatalf("List failed: %+v, err=%v", list, err)
	}
	up, err := c.Upsert(context.Background(), UpsertRequest{Channel: "ajuda", Key: "guide-04-fix-2123-0011", Body: "hello", Pin: true})
	if err != nil || up.ID != 8 || !up.Created {
		t.Fatalf("Upsert failed: %+v, err=%v", up, err)
	}
}
