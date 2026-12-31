package releases

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pakka/internal/store"
)

type fakeCommunityFetcher struct {
	rels map[string]CommunityRelease
	has  map[string]bool
	err  map[string]error
}

func (f *fakeCommunityFetcher) LatestCommunity(_ context.Context, app CommunityApp) (CommunityRelease, bool, error) {
	k := app.Key()
	if err := f.err[k]; err != nil {
		return CommunityRelease{}, false, err
	}
	return f.rels[k], f.has[k], nil
}

type failingAnnouncer struct {
	fail  bool
	posts []string
}

func (f *failingAnnouncer) Announce(_ string, content string) error {
	if f.fail {
		return errors.New("discord down")
	}
	f.posts = append(f.posts, content)
	return nil
}

func TestParseCommunityApps(t *testing.T) {
	defs := ParseCommunityApps("")
	if len(defs) != 5 {
		t.Fatalf("defaults = %d, want 5", len(defs))
	}
	if defs[4].Key() != sdToolKey || defs[0].Key() != "codeberg:ltchipotle/lemonx.binaries" || defs[1].Key() != "github:kkiiya/openjinx" || defs[2].Key() != "github:shulinbao/eden-harbor" || defs[3].Key() != "github:tiderunner/openpak-home" {
		t.Fatalf("unexpected default keys: %+v", defs)
	}
	for _, off := range []string{"off", "none", "false", "disabled", " OFF "} {
		if got := ParseCommunityApps(off); len(got) != 0 {
			t.Fatalf("ParseCommunityApps(%q) = %+v, want empty", off, got)
		}
	}
	custom := ParseCommunityApps("https://codeberg.org/ltchipotle/LemoNX.Binaries/releases, https://github.com/KKiiya/OpenJinx, https://github.com/shulinbao/eden-harbor, github:someone/tool|My Tool|Handy utility, https://github.com/KKiiya/Ryujinx-OpenPak")
	if len(custom) != 4 {
		t.Fatalf("custom = %+v", custom)
	}
	if custom[0].Name != "LemoNX" || custom[0].Author != "ltchipotle" {
		t.Fatalf("expected default metadata inheritance for LemoNX: %+v", custom[0])
	}
	if custom[1].Name != "OpenJinx" || custom[1].Repo != "KKiiya/OpenJinx" || custom[1].Forge != "github" {
		t.Fatalf("expected default metadata inheritance for OpenJinx: %+v", custom[1])
	}
	if custom[2].Name != "Eden Harbor" || custom[2].Author != "shulinbao" || custom[2].Forge != "github" {
		t.Fatalf("expected default metadata inheritance for Eden Harbor: %+v", custom[2])
	}
	if custom[3].Name != "My Tool" || custom[3].Summary != "Handy utility" || custom[3].Author != "someone" {
		t.Fatalf("custom metadata = %+v", custom[3])
	}
}

func TestCommunityWatchBaselineAndAnnounce(t *testing.T) {
	apps := DefaultCommunityApps()
	lemonKey := apps[0].Key()
	openjinxKey := apps[1].Key()
	edenKey := apps[2].Key()
	homeKey := apps[3].Key()

	fetcher := &fakeCommunityFetcher{
		rels: map[string]CommunityRelease{
			lemonKey:    {Tag: "2026.12.06-284", Name: "LemoNX 2026.12.8 (316)", HTMLURL: "https://codeberg.org/ltchipotle/LemoNX.Binaries/releases/tag/2026.12.06-284", Body: "# LemoNX\n\nBuild 316 improves interpreter speed."},
			openjinxKey: {Tag: "v1.2.4", Name: "OpenJinx v1.2.4", HTMLURL: "https://github.com/KKiiya/OpenJinx/releases/tag/v1.2.4"},
			edenKey:     {Tag: "v0.3-alpha", Name: "Eden Harbor 0.3 alpha", HTMLURL: "https://github.com/shulinbao/eden-harbor/releases/tag/v0.3-alpha"},
			homeKey:     {Tag: "v1.10.0", Name: "OpenPak HOME 1.10.0", HTMLURL: "https://github.com/tiderunner/OpenPak-Home/releases/tag/v1.10.0"},
		},
		has: map[string]bool{lemonKey: true, openjinxKey: true, edenKey: true, homeKey: true},
	}
	pub := &failingAnnouncer{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	w := NewCommunityWatcher(fetcher, apps, pub, "updates1", store.MustFiles(dir), log)
	ctx := context.Background()

	// Baseline silently.
	w.Check(ctx)
	if len(pub.posts) != 0 {
		t.Fatalf("baseline announced: %v", pub.posts)
	}

	// Steady state stays silent.
	w.Check(ctx)
	if len(pub.posts) != 0 {
		t.Fatalf("steady state announced: %v", pub.posts)
	}

	// LemoNX updates in-place (same tag, newer build name) + OpenJinx publishes new tag.
	fetcher.rels[lemonKey] = CommunityRelease{
		Tag:     "2026.12.06-284",
		Name:    "LemoNX 2026.12.10 (330)",
		HTMLURL: "https://codeberg.org/ltchipotle/LemoNX.Binaries/releases/tag/2026.12.06-284",
		Body:    "# LemoNX 2026.12.10 (330)\n\n- Faster shader loading and better controller layouts.",
	}
	fetcher.rels[openjinxKey] = CommunityRelease{
		Tag:     "v1.2.5",
		Name:    "OpenJinx v1.2.5",
		HTMLURL: "https://github.com/KKiiya/OpenJinx/releases/tag/v1.2.5",
		Body:    "### Changes\n- Improved stability when joining lobbies.",
	}

	// Transient announce failure does not advance persisted state.
	pub.fail = true
	w.Check(ctx)
	if len(pub.posts) != 0 {
		t.Fatalf("expected no posts on failure: %v", pub.posts)
	}
	pub.fail = false
	w.Check(ctx)
	if len(pub.posts) != 2 {
		t.Fatalf("posts = %d, want 2: %v", len(pub.posts), pub.posts)
	}
	if !strings.Contains(pub.posts[0], "## [Community Emulators] LemoNX 2026.12.10 (330)") ||
		!strings.Contains(pub.posts[0], "**LemoNX 2026.12.10 (330)** by **ltchipotle** is now available — Nintendo Switch emulator for iPhone, iPad and Mac.") ||
		!strings.Contains(pub.posts[0], "Faster shader loading") ||
		!strings.Contains(pub.posts[0], "\n\nDownload: https://codeberg.org/ltchipotle/LemoNX.Binaries/releases/tag/2026.12.06-284\nCommunity downloads: "+communityDownloadsURL) {
		t.Errorf("unexpected LemoNX post: %s", pub.posts[0])
	}
	if !strings.Contains(pub.posts[1], "## [Community Emulators] OpenJinx v1.2.5") ||
		!strings.Contains(pub.posts[1], "**OpenJinx v1.2.5** by **KKiiya** is now available — Nintendo Switch emulator for Windows, Linux and macOS.") ||
		!strings.Contains(pub.posts[1], "Improved stability when joining lobbies.") ||
		!strings.Contains(pub.posts[1], "\n\nDownload: https://github.com/KKiiya/OpenJinx/releases/tag/v1.2.5\nCommunity downloads: "+communityDownloadsURL) {
		t.Errorf("unexpected OpenJinx post: %s", pub.posts[1])
	}
	for _, post := range pub.posts {
		if strings.Contains(post, "<@") || strings.Contains(post, "<#") {
			t.Errorf("post should not contain Discord mentions/channels: %s", post)
		}
		if !strings.Contains(post, communityDownloadsURL) {
			t.Errorf("post missing downloads link: %s", post)
		}
	}

	// Restarting from durable store must not re-announce.
	w2 := NewCommunityWatcher(fetcher, apps, pub, "updates1", store.MustFiles(dir), log)
	w2.Check(ctx)
	if len(pub.posts) != 2 {
		t.Fatalf("re-announced after restart: %v", pub.posts)
	}
}

func TestForgeClientGitHubAndCodeberg(t *testing.T) {
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/KKiiya/OpenJinx/releases/latest" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret-tok" {
			t.Errorf("missing bearer auth: %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(forgeReleaseJSON{
			TagName:     "v1.2.5",
			Name:        "OpenJinx v1.2.5",
			PublishedAt: "2026-12-31T17:20:30Z",
			HTMLURL:     "https://github.com/KKiiya/OpenJinx/releases/tag/v1.2.5",
			Body:        "Stability fixes.",
		})
	}))
	defer ghSrv.Close()

	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/ltchipotle/LemoNX.Binaries/releases/latest" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("github token leaked to codeberg: %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(forgeReleaseJSON{
			TagName:     "2026.12.06-284",
			Name:        "LemoNX 2026.12.8 (316)",
			PublishedAt: "2026-12-07T04:20:08+01:00",
			HTMLURL:     "https://codeberg.org/ltchipotle/LemoNX.Binaries/releases/tag/2026.12.06-284",
			Body:        "Faster interpreter.",
		})
	}))
	defer cbSrv.Close()

	fc := NewForgeClient("secret-tok", 5*time.Second)
	fc.githubAPIBase = ghSrv.URL
	fc.codebergAPIBase = cbSrv.URL
	fc.backoff = nil

	ctx := context.Background()
	apps := DefaultCommunityApps()
	cbRel, ok, err := fc.LatestCommunity(ctx, apps[0])
	if err != nil || !ok || cbRel.Tag != "2026.12.06-284" || cbRel.Name != "LemoNX 2026.12.8 (316)" {
		t.Fatalf("codeberg = %+v ok=%v err=%v", cbRel, ok, err)
	}
	ghRel, ok, err := fc.LatestCommunity(ctx, apps[1])
	if err != nil || !ok || ghRel.Tag != "v1.2.5" {
		t.Fatalf("github = %+v ok=%v err=%v", ghRel, ok, err)
	}
	_, ok, err = fc.LatestCommunity(ctx, apps[2])
	if err != nil || ok {
		t.Fatalf("404 should return ok=false, err=nil: ok=%v err=%v", ok, err)
	}
}

func TestCommunityExcerptSanitizesJargonAndMentions(t *testing.T) {
	body := strings.Join([]string{
		"# Release v1.2.0",
		"---",
		"Updated NEX and 01006f8002326000 handling",
		"- Added <@12345> improved controller profiles and [setup guide](https://example.com/setup).",
		"**Full Changelog**: https://github.com/a/b/compare/v1.1...v1.2",
	}, "\n")
	got := communityExcerpt(body)
	if got != "Added improved controller profiles and setup guide." {
		t.Fatalf("excerpt = %q", got)
	}
}

func TestSDToolReleaseWatch(t *testing.T) {
	var doc forgeReleaseJSON
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/openpak/sd-tool/releases/latest" {
			t.Errorf("path %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()
	client := NewForgeClient("", time.Second)
	client.githubAPIBase = srv.URL
	pub := &failingAnnouncer{}
	st := store.MustFiles(t.TempDir())
	watcher := func() *CommunityWatcher {
		return NewCommunityWatcher(client, ParseCommunityApps("openpak/sd-tool"), pub, "updates", st, slog.Default())
	}
	set := func(tag, date string) {
		doc = forgeReleaseJSON{TagName: tag, PublishedAt: date}
		for _, suffix := range []string{"linux-arm64.tar.gz", "linux-x86_64.tar.gz", "macos-arm64.zip", "macos-x86_64.zip", "windows-arm64.zip", "windows-x86_64.zip"} {
			doc.Assets = append(doc.Assets, forgeAsset{"openpak-sd-tool-" + tag + "-" + suffix, "uploaded", 1})
		}
		doc.Assets = append(doc.Assets, forgeAsset{"SHA256SUMS.txt", "uploaded", 1})
	}
	check := func() { watcher().Check(context.Background()) }
	set("v1.0.0", "2026-12-27T12:00:00Z")
	check()
	set("v1.0.1", "2026-12-28T12:00:00Z")
	doc.Draft = true
	check()
	doc.Draft = false
	doc.Prerelease = true
	check()
	doc.Prerelease = false
	doc.Assets[0].Size = 0
	check()
	if len(pub.posts) != 0 {
		t.Fatal(pub.posts)
	}
	doc.Assets[0].Size = 100
	check()
	doc.Name = "edited"
	check()
	set("v1.0.0", "2026-12-27T12:00:00Z")
	check()
	if len(pub.posts) != 1 || !strings.Contains(pub.posts[0], "downloads#fam-openpak") || !strings.Contains(pub.posts[0], "v1.0.1") {
		t.Fatal(pub.posts)
	}
}

func TestCommunityReleaseAudience(t *testing.T) {
	const prefix = "## [Community Emulators] "
	release := CommunityRelease{Tag: "1.0", Body: "## [ACNH] Not an audience"}
	for _, app := range DefaultCommunityApps() {
		want := app.Key() != sdToolKey && app.Key() != "github:tiderunner/openpak-home"
		if strings.HasPrefix(formatCommunityAnnouncement(app, release), prefix) != want {
			t.Errorf("wrong audience for %s", app.Key())
		}
	}
	copycat := CommunityApp{Forge: "github", Repo: "other/LemoNX.Binaries", Name: "[Community Emulators] LemoNX", Summary: "Switch emulator"}
	if strings.HasPrefix(formatCommunityAnnouncement(copycat, release), prefix) {
		t.Fatal("unreviewed project selected the emulator audience")
	}
}

func TestFormatCommunityAnnouncements(t *testing.T) {
	apps := DefaultCommunityApps()

	edenPost := formatCommunityAnnouncement(apps[2], CommunityRelease{
		Tag:     "v0.3-alpha",
		Name:    "Eden Harbor 0.3 alpha",
		HTMLURL: "https://github.com/shulinbao/eden-harbor/releases/tag/v0.3-alpha",
		Body:    "- Improved dual-screen companion performance in Eden Harbor.",
	})
	for _, want := range []string{
		"## [Community Emulators] Eden Harbor 0.3 alpha",
		"**Eden Harbor 0.3 alpha** by **shulinbao** is now available — Nintendo Switch emulator for Android with OpenPak online play and dual-screen companion support.",
		"> Improved dual-screen companion performance in Eden Harbor.",
		"\n\nDownload: https://github.com/shulinbao/eden-harbor/releases/tag/v0.3-alpha\nCommunity downloads: " + communityDownloadsURL,
	} {
		if !strings.Contains(edenPost, want) {
			t.Errorf("Eden Harbor post missing %q:\n%s", want, edenPost)
		}
	}

	homePost := formatCommunityAnnouncement(apps[3], CommunityRelease{
		Tag:     "v1.10.0",
		Name:    "OpenPak HOME 1.10.0",
		HTMLURL: "https://github.com/tiderunner/OpenPak-Home/releases/tag/v1.10.0",
		Body:    "- Added updated Community icons.",
	})
	for _, want := range []string{
		"## ⬆️ Community App: OpenPak HOME v1.10.0",
		"**OpenPak HOME v1.10.0** by **tiderunner** is now available — Switch 2 style HOME menu homebrew app for Nintendo Switch.",
		"> Added updated Community icons.",
		"\n\nDownload: https://github.com/tiderunner/OpenPak-Home/releases/tag/v1.10.0\nCommunity downloads: " + communityDownloadsURL,
	} {
		if !strings.Contains(homePost, want) {
			t.Errorf("OpenPak HOME post missing %q:\n%s", want, homePost)
		}
	}

	// Missing direct download URL still keeps a blank line before Community downloads.
	noLink := formatCommunityAnnouncement(CommunityApp{
		Forge:   "github",
		Repo:    "someone/tool",
		Name:    "My Tool",
		Summary: "Handy utility.",
		Author:  "someone",
	}, CommunityRelease{
		Tag:  "v1.0.0",
		Body: "Initial release.",
	})
	if !strings.Contains(noLink, "**My Tool v1.0.0** by **someone** is now available — Handy utility.") {
		t.Errorf("unexpected summary punctuation in post:\n%s", noLink)
	}
	if !strings.Contains(noLink, "> Initial release.\n\nCommunity downloads: "+communityDownloadsURL) {
		t.Errorf("missing blank line before Community downloads:\n%s", noLink)
	}
}
