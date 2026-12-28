package releases

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"pakka/internal/store"
)

const sdToolKey = "github:openpak/sd-tool"

const communityDownloadsURL = "https://openpak.org/downloads#fam-community"

// CommunityRelease is the latest published release from a community project's forge.
type CommunityRelease struct {
	Tag         string
	Name        string
	PublishedAt string
	HTMLURL     string
	Body        string
}

// CommunityApp identifies a community-built app or emulator watched for new releases.
type CommunityApp struct {
	Forge       string // "github" or "codeberg"
	Repo        string // "owner/name"
	Name        string // display name
	Summary     string // short plain-language description
	Author      string // maintainer handle
	ReleasesURL string // fallback link when the forge omits html_url
}

// Key uniquely identifies the watched repo across restarts.
func (a CommunityApp) Key() string {
	return strings.ToLower(strings.TrimSpace(a.Forge) + ":" + strings.TrimSpace(a.Repo))
}

// CommunityFetcher resolves a watched community project to its latest release.
// ok=false means no published release exists yet; that is not an error.
type CommunityFetcher interface {
	LatestCommunity(ctx context.Context, app CommunityApp) (CommunityRelease, bool, error)
}

var defaultCommunityApps = []CommunityApp{
	{
		Forge:       "codeberg",
		Repo:        "ltchipotle/LemoNX.Binaries",
		Name:        "LemoNX",
		Summary:     "Nintendo Switch emulator for iPhone, iPad and Mac",
		Author:      "ltchipotle",
		ReleasesURL: "https://codeberg.org/ltchipotle/LemoNX.Binaries/releases",
	},
	{
		Forge:       "github",
		Repo:        "KKiiya/Ryujinx-OpenPak",
		Name:        "Ryujinx-OpenPak",
		Summary:     "Nintendo Switch emulator for Windows, Linux and macOS",
		Author:      "KKiiya",
		ReleasesURL: "https://github.com/KKiiya/Ryujinx-OpenPak/releases/latest",
	},
	{
		Forge:       "github",
		Repo:        "shulinbao/eden-harbor",
		Name:        "Eden Harbor",
		Summary:     "Nintendo Switch emulator for Android with OpenPak online play and dual-screen companion support",
		Author:      "shulinbao",
		ReleasesURL: "https://github.com/shulinbao/eden-harbor/releases/latest",
	},
	{
		Forge:       "github",
		Repo:        "tiderunner/OpenPak-Home",
		Name:        "OpenPak HOME",
		Summary:     "Switch 2 style HOME menu homebrew app for Nintendo Switch",
		Author:      "tiderunner",
		ReleasesURL: "https://github.com/tiderunner/OpenPak-Home/releases/latest",
	},
	{Forge: "github", Repo: "openpak/sd-tool", Name: "OpenPak SD Tool", ReleasesURL: "https://github.com/openpak/sd-tool/releases"},
}

// DefaultCommunityApps returns a copy of the built-in watched community apps.
func DefaultCommunityApps() []CommunityApp {
	out := make([]CommunityApp, len(defaultCommunityApps))
	copy(out, defaultCommunityApps)
	return out
}

// ParseCommunityApps parses PAKKA_COMMUNITY_RELEASES.
// Empty returns the built-in defaults; "off"/"none"/"false"/"disabled" disables
// the watcher; otherwise entries are comma-separated specs of the form:
//
//	[forge:]owner/repo[|Display Name[|Short description]]
//
// Full GitHub or Codeberg repository/releases URLs are also accepted.
func ParseCommunityApps(raw string) []CommunityApp {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultCommunityApps()
	}
	switch strings.ToLower(raw) {
	case "off", "none", "false", "disabled":
		return nil
	}
	defaultsByKey := make(map[string]CommunityApp, len(defaultCommunityApps))
	for _, d := range defaultCommunityApps {
		defaultsByKey[d.Key()] = d
	}
	seen := map[string]bool{}
	var out []CommunityApp
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.Split(item, "|")
		forge, repo, ok := parseCommunitySpec(parts[0])
		if !ok {
			continue
		}
		app := CommunityApp{Forge: forge, Repo: repo}
		if def, found := defaultsByKey[app.Key()]; found {
			app = def
		} else {
			owner, name, _ := strings.Cut(repo, "/")
			app.Name = name
			app.Author = owner
			app.ReleasesURL = defaultReleasesURL(forge, repo)
		}
		if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
			app.Name = strings.TrimSpace(parts[1])
		}
		if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
			app.Summary = strings.TrimSpace(parts[2])
		}
		if seen[app.Key()] {
			continue
		}
		seen[app.Key()] = true
		out = append(out, app)
	}
	return out
}

func parseCommunitySpec(spec string) (forge, repo string, ok bool) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", false
	}
	if strings.HasPrefix(spec, "https://") || strings.HasPrefix(spec, "http://") {
		u, err := url.Parse(spec)
		if err != nil {
			return "", "", false
		}
		host := strings.ToLower(u.Hostname())
		switch host {
		case "github.com", "www.github.com":
			forge = "github"
		case "codeberg.org", "www.codeberg.org":
			forge = "codeberg"
		default:
			return "", "", false
		}
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) < 2 || segs[0] == "" || segs[1] == "" {
			return "", "", false
		}
		name := strings.TrimSuffix(segs[1], ".git")
		return forge, segs[0] + "/" + name, true
	}
	forge = "github"
	if pfx, rest, has := strings.Cut(spec, ":"); has {
		switch strings.ToLower(strings.TrimSpace(pfx)) {
		case "github", "codeberg":
			forge = strings.ToLower(strings.TrimSpace(pfx))
			spec = strings.TrimSpace(rest)
		default:
			return "", "", false
		}
	}
	owner, name, has := strings.Cut(spec, "/")
	owner = strings.TrimSpace(owner)
	name = strings.TrimSuffix(strings.TrimSpace(name), ".git")
	if !has || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	return forge, owner + "/" + name, true
}

func defaultReleasesURL(forge, repo string) string {
	switch forge {
	case "codeberg":
		return "https://codeberg.org/" + repo + "/releases"
	default:
		return "https://github.com/" + repo + "/releases/latest"
	}
}

// ForgeClient fetches latest releases from GitHub and Codeberg APIs.
type ForgeClient struct {
	githubToken     string
	githubAPIBase   string
	codebergAPIBase string
	client          *http.Client
	backoff         []time.Duration
}

// NewForgeClient builds a multi-forge releases client.
func NewForgeClient(githubToken string, timeout time.Duration) *ForgeClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &ForgeClient{
		githubToken:     githubToken,
		githubAPIBase:   "https://api.github.com",
		codebergAPIBase: "https://codeberg.org/api/v1",
		client:          &http.Client{Timeout: timeout},
		backoff:         []time.Duration{30 * time.Second, 90 * time.Second, 240 * time.Second},
	}
}

type forgeAsset struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Size  int64  `json:"size"`
}

type forgeReleaseJSON struct {
	Assets      []forgeAsset `json:"assets"`
	TagName     string       `json:"tag_name"`
	Name        string       `json:"name"`
	PublishedAt string       `json:"published_at"`
	HTMLURL     string       `json:"html_url"`
	Body        string       `json:"body"`
	Draft       bool         `json:"draft"`
	Prerelease  bool         `json:"prerelease"`
}

// LatestCommunity fetches the latest published release from GitHub or Codeberg.
func (c *ForgeClient) LatestCommunity(ctx context.Context, app CommunityApp) (CommunityRelease, bool, error) {
	var endpoint string
	var isGitHub bool
	switch strings.ToLower(app.Forge) {
	case "github":
		endpoint = strings.TrimRight(c.githubAPIBase, "/") + "/repos/" + app.Repo + "/releases/latest"
		isGitHub = true
	case "codeberg":
		endpoint = strings.TrimRight(c.codebergAPIBase, "/") + "/repos/" + app.Repo + "/releases/latest"
	default:
		return CommunityRelease{}, false, fmt.Errorf("unsupported forge %q", app.Forge)
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		rel, ok, retry, err := c.fetch(ctx, endpoint, isGitHub, app.Key() == sdToolKey)
		if err == nil {
			return rel, ok, nil
		}
		lastErr = err
		if !retry || attempt >= len(c.backoff) {
			return CommunityRelease{}, false, lastErr
		}
		timer := time.NewTimer(c.backoff[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return CommunityRelease{}, false, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *ForgeClient) fetch(ctx context.Context, endpoint string, isGitHub, sdTool bool) (rel CommunityRelease, ok bool, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return CommunityRelease{}, false, false, err
	}
	req.Header.Set("User-Agent", "openpak-pakka")
	if isGitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
		if c.githubToken != "" {
			req.Header.Set("Authorization", "Bearer "+c.githubToken)
		}
	} else {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return CommunityRelease{}, false, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return CommunityRelease{}, false, false, nil
	case http.StatusForbidden, http.StatusTooManyRequests:
		return CommunityRelease{}, false, true, fmt.Errorf("forge %s: status %d", endpoint, resp.StatusCode)
	default:
		return CommunityRelease{}, false, false, fmt.Errorf("forge %s: status %d", endpoint, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return CommunityRelease{}, false, false, err
	}
	var doc forgeReleaseJSON
	if err := json.Unmarshal(b, &doc); err != nil {
		return CommunityRelease{}, false, false, err
	}
	if doc.Draft || doc.Prerelease || (strings.TrimSpace(doc.TagName) == "" && strings.TrimSpace(doc.Name) == "") || (sdTool && !sdToolReady(doc)) {
		return CommunityRelease{}, false, false, nil
	}
	return CommunityRelease{
		Tag:         strings.TrimSpace(doc.TagName),
		Name:        strings.TrimSpace(doc.Name),
		PublishedAt: strings.TrimSpace(doc.PublishedAt),
		HTMLURL:     strings.TrimSpace(doc.HTMLURL),
		Body:        doc.Body,
	}, true, false, nil
}

var sdToolTag = regexp.MustCompile(`^v[0-9]+[.][0-9]+[.][0-9]+$`)

func sdToolReady(doc forgeReleaseJSON) bool {
	if !sdToolTag.MatchString(doc.TagName) {
		return false
	}
	if _, err := time.Parse(time.RFC3339, doc.PublishedAt); err != nil {
		return false
	}
	assets := map[string]bool{}
	for _, a := range doc.Assets {
		if a.State == "uploaded" && a.Size > 0 {
			assets[a.Name] = true
		}
	}
	for _, platform := range []string{"linux", "windows", "macos"} {
		ext := ".zip"
		if platform == "linux" {
			ext = ".tar.gz"
		}
		for _, arch := range []string{"arm64", "x86_64"} {
			if !assets["openpak-sd-tool-"+doc.TagName+"-"+platform+"-"+arch+ext] {
				return false
			}
		}
	}
	return assets["SHA256SUMS.txt"]
}

type communitySeen struct {
	PublishedAt string `json:"published_at,omitempty"`
	Tag         string `json:"tag"`
	Name        string `json:"name,omitempty"`
}

// CommunityWatcher polls community-built emulators and apps for new releases
// and posts public announcements when a new version lands. The first sight of
// each project baselines silently so deployments never spam old releases.
type CommunityWatcher struct {
	fetcher  CommunityFetcher
	apps     []CommunityApp
	public   Announcer
	publicID string
	doc      store.Doc
	durable  bool
	log      *slog.Logger

	mu    sync.Mutex
	state map[string]communitySeen
}

// NewCommunityWatcher builds the watcher, restoring persisted state from st.
func NewCommunityWatcher(fetcher CommunityFetcher, apps []CommunityApp, public Announcer, publicID string, st *store.Store, log *slog.Logger) *CommunityWatcher {
	w := &CommunityWatcher{
		fetcher:  fetcher,
		apps:     apps,
		public:   public,
		publicID: publicID,
		log:      log,
		state:    map[string]communitySeen{},
	}
	if !st.Durable() {
		return w
	}
	w.doc = st.Doc("community-releases")
	var saved map[string]communitySeen
	if err := w.doc.Load(&saved); err != nil {
		log.Warn("community releases: state unreadable, memory only", "err", err)
	} else {
		w.state = saved
		if w.state == nil {
			w.state = map[string]communitySeen{}
		}
		w.durable = true
	}
	return w
}

// Run polls on an interval until ctx ends.
func (w *CommunityWatcher) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	w.Check(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.Check(ctx)
		}
	}
}

// Check performs one poll pass across all watched community apps.
func (w *CommunityWatcher) Check(ctx context.Context) {
	for _, app := range w.apps {
		rel, ok, err := w.fetcher.LatestCommunity(ctx, app)
		if err != nil {
			w.log.Warn("community releases: lookup failed", "app", app.Name, "repo", app.Key(), "err", err)
			continue
		}
		if !ok {
			continue
		}
		key := app.Key()
		next := communitySeen{Tag: rel.Tag, Name: rel.Name}
		if key == sdToolKey {
			next.PublishedAt = rel.PublishedAt
		}

		w.mu.Lock()
		prev, known := w.state[key]
		if !known {
			w.state[key] = next
			w.saveLocked()
			w.mu.Unlock()
			continue
		}
		if (prev.Tag == next.Tag && prev.Name == next.Name) || (key == sdToolKey && (prev.Tag == next.Tag || prev.PublishedAt >= next.PublishedAt)) {
			w.mu.Unlock()
			continue
		}
		w.mu.Unlock()

		msg := formatCommunityAnnouncement(app, rel)
		if w.publicID == "" || w.public == nil {
			continue
		}
		if err := w.public.Announce(w.publicID, msg); err != nil {
			w.log.Error("community releases: announce failed", "app", app.Name, "err", err)
			continue
		}

		w.mu.Lock()
		w.state[key] = next
		w.saveLocked()
		w.mu.Unlock()
	}
}

func (w *CommunityWatcher) saveLocked() {
	if !w.durable {
		return
	}
	if err := w.doc.Save(w.state); err != nil {
		w.log.Warn("community releases: state unwritable", "err", err)
	}
}

func communityVersion(app CommunityApp, rel CommunityRelease) string {
	tag := strings.TrimSpace(rel.Tag)
	name := strings.TrimSpace(rel.Name)
	if name != "" {
		trimmed := name
		if app.Name != "" && len(trimmed) >= len(app.Name) && strings.EqualFold(trimmed[:len(app.Name)], app.Name) {
			trimmed = strings.TrimLeft(trimmed[len(app.Name):], " \t:-–—")
		}
		trimmed = strings.TrimSpace(trimmed)
		if trimmed != "" {
			if tag == "" {
				return trimmed
			}
			// Prefer the tag when the release name simply wraps it (e.g. "OpenPak v1.1.6" or "OpenPak HOME 1.10.0").
			if strings.EqualFold(trimmed, tag) ||
				strings.EqualFold("v"+trimmed, tag) ||
				strings.HasSuffix(strings.ToLower(trimmed), " "+strings.ToLower(tag)) {
				return tag
			}
			return trimmed
		}
	}
	if tag != "" {
		return tag
	}
	return "new release"
}

// Only reviewed repositories select the collection. Use player-facing
// platform labels for third-party builds with legacy project names.
func emulatorReleaseTitle(app CommunityApp) string {
	switch app.Key() {
	case "github:kkiiya/ryujinx-openpak":
		return "Switch emulator for Windows, Linux and macOS"
	case "github:shulinbao/eden-harbor":
		return "Switch emulator for Android"
	case "codeberg:ltchipotle/lemonx.binaries":
		return "LemoNX"
	}
	return ""
}

func formatCommunityAnnouncement(app CommunityApp, rel CommunityRelease) string {
	if app.Key() == sdToolKey {
		return fmt.Sprintf("## OpenPak SD Tool %s is available\n\nCheck your console’s SD card, update files or make a backup on Windows, macOS and Linux. Keep your original card until the new one works.\n\nDownload: https://openpak.org/downloads#fam-openpak\nRelease notes: https://github.com/openpak/sd-tool/releases/tag/%s", rel.Tag, rel.Tag)
	}
	version := sanitizeAnnouncementText(communityVersion(app, rel))
	name := sanitizeAnnouncementText(app.Name)
	summary := sanitizeAnnouncementText(app.Summary)
	author := sanitizeAnnouncementText(app.Author)

	var sb strings.Builder
	if title := emulatorReleaseTitle(app); title != "" {
		fmt.Fprintf(&sb, "## [Community Emulators] %s", title)
		if version != "" && !legacyProject.MatchString(version) {
			fmt.Fprintf(&sb, " (%s)", version)
		}
		if author != "" && !legacyProject.MatchString(author) {
			fmt.Fprintf(&sb, "\n\nA new build from **%s** is available.", author)
		}
	} else {
		var detail string
		switch {
		case summary != "" && author != "":
			detail = fmt.Sprintf(" (community-built %s, by %s)", summary, author)
		case summary != "":
			detail = fmt.Sprintf(" (community-built %s)", summary)
		case author != "":
			detail = fmt.Sprintf(" (community-built by %s)", author)
		default:
			detail = " (community-built)"
		}
		fmt.Fprintf(&sb, "## ⬆️ Community Release: %s (%s)\n\nA new release of **%s**%s is available.", name, version, name, detail)
	}

	if excerpt := communityExcerpt(rel.Body); excerpt != "" {
		fmt.Fprintf(&sb, "\n\n### What's new\n> %s", excerpt)
	}

	dlURL := strings.TrimSpace(rel.HTMLURL)
	if dlURL == "" {
		dlURL = app.ReleasesURL
	}
	if dlURL != "" && !legacyProject.MatchString(dlURL) {
		fmt.Fprintf(&sb, "\n\nDownload: %s", dlURL)
	}
	fmt.Fprintf(&sb, "\nCommunity downloads: %s", communityDownloadsURL)
	return sb.String()
}

var (
	legacyProject         = regexp.MustCompile(`(?i)\b(ryujinx|citron|cemu|dolphin|eden)\b`)
	communityHexTitleRe   = regexp.MustCompile(`(?i)\b(?:0100|000500|000400|01fe)[0-9a-f]{10,12}\b`)
	communityJargonRe     = regexp.MustCompile(`(?i)\b(?:nex|npln|bcat|boss|datastore|playlog|switch-nexd|nx-baas|bcatserve|nn-account|shop-core|4tu)\b`)
	communityMDLinkRe     = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)]+)\)`)
	communityBareURLRe    = regexp.MustCompile(`(?i)^https?://\S+$`)
	communityRuleRe       = regexp.MustCompile(`^[-*_=\s]{3,}$`)
	communityDiscordTagRe = regexp.MustCompile(`<[@#][^>]*>`)
)

func sanitizeAnnouncementText(s string) string {
	s = communityDiscordTagRe.ReplaceAllString(s, "")
	return strings.TrimSpace(strings.Join(strings.Fields(s), " "))
}

// communityExcerpt extracts the first clean, player-facing line from release notes.
func communityExcerpt(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	for _, raw := range strings.Split(body, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "<!--") || strings.HasPrefix(line, "![") {
			continue
		}
		if communityRuleRe.MatchString(line) {
			continue
		}
		for _, pfx := range []string{"- ", "* ", "• "} {
			if strings.HasPrefix(line, pfx) {
				line = strings.TrimSpace(strings.TrimPrefix(line, pfx))
				break
			}
		}
		line = communityMDLinkRe.ReplaceAllString(line, "$1")
		line = communityDiscordTagRe.ReplaceAllString(line, "")
		line = strings.Join(strings.Fields(line), " ")
		if line == "" || communityBareURLRe.MatchString(line) {
			continue
		}
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "**full changelog**") || strings.HasPrefix(lower, "full changelog") {
			continue
		}
		if legacyProject.MatchString(line) || communityHexTitleRe.MatchString(line) || communityJargonRe.MatchString(line) {
			continue
		}
		runes := []rune(line)
		if len(runes) > 300 {
			return string(runes[:300]) + "…"
		}
		return line
	}
	return ""
}
