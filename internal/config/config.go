// Package config loads harness configuration from the environment. Every
// value has a safe local default. Live-check targets come only from here
// (approved destinations); request bodies must never supply targets.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the static harness configuration.
type Config struct {
	// Addr is the HTTP listen address. Default loopback, port >= 20000.
	Addr string
	// DNSHost is the host the dns.resolve check looks up.
	DNSHost string
	// TCPAddr is the address the tcp.connect check dials. Empty means the
	// check reports skipped until a target is configured.
	TCPAddr string
	// HealthURL is the URL the http.health check fetches. Empty means the
	// check reports skipped until a target is configured.
	HealthURL string
	// CheckTimeout bounds every check (short-lived request context).
	CheckTimeout time.Duration
	// MaxRuns bounds concurrent diagnostic runs.
	MaxRuns int
	// AgyEnabled turns on the agy CLI model backend. Defaults to true when any
	// model/provider/key override is configured; explicit PAKKA_AGY_ENABLED
	// always wins.
	AgyEnabled bool
	// AgyBin is the agy executable name or path (default "agy").
	AgyBin string
	// AgyModel is the default --model slug (empty = agy's configured default).
	AgyModel string
	// AgyEffort is the default --effort level (empty = agy's default).
	AgyEffort string
	// AgyMonitorModel and AgyMonitorEffort pin a lightweight/fast model for
	// high-volume monitoring and classification (chat moderation screening,
	// support channel routing). Empty inherits AgyModel / AgyEffort.
	AgyMonitorModel  string
	AgyMonitorEffort string
	// AgyDecisionModel and AgyDecisionEffort pin a stronger model for
	// reasoning and decision making (investigations, moderator agent,
	// second-pass moderation confirmation). Empty inherits AgyModel / AgyEffort.
	AgyDecisionModel  string
	AgyDecisionEffort string
	// AgyTriageModel and AgyTriageEffort pin the model used to validate and
	// reply in Discord #help and #bug-reports. Empty inherits AgyDecisionModel / AgyDecisionEffort.
	AgyTriageModel  string
	AgyTriageEffort string
	// AgyProvider optionally sets agy's modelProvider (e.g. "gemini").
	AgyProvider string
	// AgyGeminiAPIKey optionally sets GEMINI_API_KEY for agy (server-side only).
	AgyGeminiAPIKey string
	// AgyWorkDir is an empty directory used as cmd.Dir for agy subprocesses.
	AgyWorkDir string
	// AgyTimeout bounds a single agy invocation (default 120s).
	AgyTimeout       time.Duration
	AgyMaxConcurrent int
	// ModMonitorEnabled enables chat conversation monitoring and moderation
	// flagging across Discord, player chat, and /v1/moderation/messages.
	ModMonitorEnabled    bool
	ModAllChannels       bool
	DiscordPublicSupport bool
	// ModReviewChannel receives flagged chat cases with moderator action buttons
	// (defaults to LogModChannel).
	ModReviewChannel string
	// ModChannels optionally restricts which Discord channel IDs are monitored
	// (empty = all non-staff channels in allowed guilds).
	ModChannels []string
	// ModCooldown suppresses repeat moderation flags per (source, room, author).
	ModCooldown time.Duration
	// ModMinSeverity filters flags below this level (low|medium|high).
	ModMinSeverity string
	// ModIngestKey optionally secures POST /v1/moderation/messages.
	ModIngestKey string
	// InvestigateSteps bounds model turns per investigation.
	InvestigateSteps int
	// DiscordToken is the bot token, server-side only.
	DiscordToken string
	// DiscordGuilds allowlists guild IDs (empty = all guilds).
	DiscordGuilds []string
	// DiscordPrefix is the command prefix.
	DiscordPrefix string
	// DiscordGateway opens the gateway connection (false = REST-only alerts).
	DiscordGateway        bool
	DiscordStickyChannels []string
	// DiscordChannels gates command responses to these channel IDs (empty = all).
	DiscordChannels []string
	// DiscordOpsChannels gates reserved commands (empty = no restriction).
	DiscordOpsChannels []string
	// DiscordModRoles grants staff access (empty = owner only).
	DiscordModRoles   []string
	DiscordStaffGuild string
	// DiscordStatusChannel receives automatic outage alerts (empty = disabled).
	DiscordStatusChannel string
	// DiscordWelcomeChannel receives newcomer welcomes (empty = disabled).
	DiscordWelcomeChannel string
	// DiscordWelcomeInterval paces welcome passes.
	DiscordWelcomeInterval time.Duration
	// StatusTargetsRaw lists monitor targets as name=url pairs.
	StatusTargetsRaw string
	// StatusInterval paces monitor polls.
	StatusInterval time.Duration
	// SupportSetupChannel scopes setup questions (empty = routing disabled).
	SupportSetupChannel string
	// SupportHelpChannels lists additional help channels monitored by Neon
	// triage (CSV of channel IDs or id=lang pairs, e.g. 123=pt,456=es).
	SupportHelpChannels []string
	// SupportConnectionChannel scopes connection questions. Empty merges
	// them into the setup (help) channel instead of disabling routing.
	SupportConnectionChannel string
	// SupportBugChannel scopes bug reports.
	SupportBugChannel string
	SuggestionsForum  string
	BugBridgeKey      string
	// DiscordTriageEnabled enables Neon-powered validity checking and inline
	// replies in SupportSetupChannel (#help) and SupportBugChannel (#bug-reports).
	// Defaults to true when AgyEnabled and at least one support channel is set.
	DiscordTriageEnabled bool
	// TriageCooldown paces repeat triage replies per (author, channel).
	TriageCooldown time.Duration
	// CommunityURL and CommunityPublishKey reach openpak-chat's X-Publish-Key
	// endpoints (used for Community Help forum seeding, lookup, and publishing).
	CommunityURL          string
	CommunityPublishKey   string
	HelpForumSyncEnabled  bool
	HelpForumAutoAdd      bool
	HelpForumSyncInterval time.Duration
	GuidesMediaBaseURL    string
	// T3WebhookURL, optional T3FollowupWebhookURL, and T3WebhookSecret trigger
	// T3 Code investigation threads and follow-ups for validated bug reports.
	T3WebhookURL         string
	T3FollowupWebhookURL string
	T3WebhookSecret      string
	// DiscordTicketsForum is the staff-only Discord Forum channel where every
	// website, app, and Discord support ticket becomes one post (empty = disabled).
	DiscordTicketsForum string
	// DiscordTicketPanelChannel is the default public channel for the
	// "Open a Support Ticket" button panel.
	DiscordTicketPanelChannel string
	// TicketsWebsiteURL and TicketsWebsiteKey reach website's /internal/tickets/*
	// endpoints (defaulting to PAKKA_DISCORD_GATE_URL / PAKKA_DISCORD_GATE_KEY).
	TicketsWebsiteURL  string
	TicketsWebsiteKey  string
	TicketsAutoResolve bool
	// TicketsPublicURL is the public website origin used for /admin/tickets links.
	TicketsPublicURL string
	// TicketsIngestKey secures POST /v1/tickets/events (defaults to TicketsWebsiteKey).
	TicketsIngestKey string
	ReportSnapshot   string
	// LogModChannel receives moderation signals (empty = disabled).
	LogModChannel string
	// LogOpsChannel receives service errors/warnings (empty = disabled).
	LogOpsChannel string
	// LogWatchUnits limits watched units (glob list, default openpak-*).
	LogWatchUnits []string
	// EshopAPIBase is the store admin API root (nx-baas game-API
	// listener). Empty disables the eShop watcher.
	EshopAPIBase string
	// EshopInternalKey is the X-Internal-Key for the store admin API.
	EshopInternalKey string
	// EshopSources maps 4TU package names to upstream repo slugs
	// (sources.json format): inline JSON, or @path to read the file.
	// Empty means catalog-derived tracking only.
	EshopSources string
	// EshopInterval paces eShop catalog/upstream polls.
	EshopInterval time.Duration
	// GitHubToken lifts the releases rate limit (else 60 req/hour).
	GitHubToken string
	// EshopSyncCommand runs the sync pipeline (hbstore-tools) that builds
	// new NSPs and publishes them. Empty = detect and announce only.
	EshopSyncCommand string
	// EshopSyncTimeout kills a hung sync run.
	EshopSyncTimeout time.Duration
	// EshopSyncCooldown paces sync runs.
	EshopSyncCooldown time.Duration
	// AlertsChannel receives tagged staff alerts ([Area - service]): eShop
	// drift and sync progress plus the status-monitor mirror. Empty disables
	// the eShop watcher (the mirror just stays off). Staff-only.
	AlertsChannel string
	// EshopAnnounceChannel receives the standardized public post when an
	// update lands (empty = eShop watcher disabled).
	EshopAnnounceChannel string
	// MatchmakingChannel is the single LFG channel the sweeper expires
	// (empty = sweeper disabled). Also links the find-players FAQ answer.
	MatchmakingChannel string
	// MatchmakingMaxAge is how long an LFG post lives before expiring.
	MatchmakingMaxAge time.Duration
	// StatusDownAfter is how many consecutive failures page (damping).
	StatusDownAfter int
	// StatusDependsRaw lists monitor dependencies as child=parent pairs.
	StatusDependsRaw string
	// NewsAdminBase is the news admin API root (internal network only).
	NewsAdminBase string
	// NewsAdminKey is the X-Internal-Key for the news admin API.
	NewsAdminKey string
	// ReleaseWatch lists repos (openpak/* short names or full slugs) whose
	// latest release is nudged once it ages past the rollout window.
	// Empty disables the release watch.
	ReleaseWatch string
	// ReleaseStaleAfter is how old a release may get before staff is
	// nudged to confirm its rollout.
	ReleaseStaleAfter time.Duration
	// CommunityReleases lists community-built emulators/apps watched for new
	// releases to announce publicly. Empty uses the built-in defaults;
	// "off"/"none" disables the watcher.
	CommunityReleases string
	// CommunityReleasesInterval paces community release polls.
	CommunityReleasesInterval time.Duration
	// EshopDigestInterval paces the staff digest of titles behind upstream.
	EshopDigestInterval time.Duration
	// EshopBrokenAfter is how long a package may stay in the sync's broken
	// set before staff is alerted.
	EshopBrokenAfter time.Duration
	// ShopConsoles names the consoles whose shops Pakka manages (broken
	// tracker, staff commands), comma separated. Default: switch.
	ShopConsoles string
	// ShopCoreURL and ShopCoreKey reach shop-core, the console-neutral shop
	// catalog that holds the durable broken-package state. Empty = the
	// Switch tracker stays on the legacy state doc and other consoles are
	// memory only.
	ShopCoreURL string
	ShopCoreKey string
	// Splatfest configuration across Splatoon 1 (Wii U), Splatoon 2, and Splatoon 3 (Switch).
	SplatfestEnabled       bool
	SplatfestInterval      time.Duration
	SplatfestS1URL         string
	SplatfestS1JuddURL     string
	SplatfestS1JuddKey     string
	SplatfestS1PublishURL  string
	SplatfestS1PublishKey  string
	SplatfestS2URL         string
	SplatfestS2PublishURL  string
	SplatfestS2PublishKey  string
	SplatfestS2InternalKey string
	SplatfestS3URL         string
	SplatfestS3AdminKey    string
	RewardsURL             string
	RewardsAdminKey        string
	SplatfestCommunityS1   string
	SplatfestCommunityS2   string
	SplatfestCommunityS3   string
	// Unified live-events orchestration across S3 (Big Run/Eggstra Work/Challenge), MK8/MK8D, ARMS, SV, T99.
	EventsEnabled  bool
	EventsInterval time.Duration
	MK8URL         string
	MK8AdminKey    string
	MK8DURL        string
	MK8DAdminKey   string
	ArmsURL        string
	ArmsAdminKey   string
	BCATURL        string
	BCATAdminKey   string
	T99URL         string
	T99InternalKey string
	// PakkaOfficial recurring weekend gift & visit events (nx-baas internal API).
	NXBaasURL              string
	NXBaasInternalKey      string
	OfficialEventsInterval time.Duration
	// StateDir persists watcher state across restarts (broken first-seen).
	// Empty keeps memory only.
	StateDir string
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// getenvFirst returns the first set variable, else def.
func getenvFirst(def string, keys ...string) string {
	for _, key := range keys {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return def
}

// Load reads configuration from the environment, after loading ./.env when
// present (plain environment variables take precedence).
func Load() Config {
	loadDotEnv(".")
	agyModel := strings.TrimSpace(os.Getenv("PAKKA_AGY_MODEL"))
	agyEffort := strings.TrimSpace(os.Getenv("PAKKA_AGY_EFFORT"))
	agyMonitorModel := getenv("PAKKA_AGY_MONITOR_MODEL", agyModel)
	agyMonitorEffort := getenv("PAKKA_AGY_MONITOR_EFFORT", agyEffort)
	agyDecisionModel := getenv("PAKKA_AGY_DECISION_MODEL", agyModel)
	agyDecisionEffort := getenv("PAKKA_AGY_DECISION_EFFORT", agyEffort)
	agyTriageModel := getenv("PAKKA_AGY_TRIAGE_MODEL", agyDecisionModel)
	agyTriageEffort := getenv("PAKKA_AGY_TRIAGE_EFFORT", agyDecisionEffort)
	agyProvider := strings.TrimSpace(os.Getenv("PAKKA_AGY_PROVIDER"))
	agyGeminiKey := strings.TrimSpace(os.Getenv("PAKKA_AGY_GEMINI_API_KEY"))
	agyDefaultEnabled := agyModel != "" || agyMonitorModel != "" || agyDecisionModel != "" || agyTriageModel != "" || agyProvider != "" || agyGeminiKey != ""
	agyEnabled := getenvBool("PAKKA_AGY_ENABLED", agyDefaultEnabled)
	logModChannel := os.Getenv("PAKKA_DISCORD_MODLOG_CHANNEL")
	modReviewChannel := getenv("PAKKA_DISCORD_MOD_REVIEW_CHANNEL", logModChannel)
	modMonitorDefault := agyEnabled && modReviewChannel != ""
	supportSetupChannel := os.Getenv("PAKKA_DISCORD_SETUP_CHANNEL")
	supportHelpChannels := splitCSV(os.Getenv("PAKKA_DISCORD_HELP_CHANNELS"))
	supportBugChannel := os.Getenv("PAKKA_DISCORD_BUG_CHANNEL")
	discordTriageDefault := agyEnabled && (supportSetupChannel != "" || len(supportHelpChannels) > 0 || supportBugChannel != "")
	communityURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_COMMUNITY_URL")), "/")
	communityPublishKey := strings.TrimSpace(os.Getenv("PAKKA_COMMUNITY_PUBLISH_KEY"))
	helpForumSyncDefault := communityURL != "" && communityPublishKey != ""
	helpForumSyncEnabled := getenvBool("PAKKA_HELP_FORUM_SYNC", helpForumSyncDefault)
	helpForumAutoAdd := getenvBool("PAKKA_HELP_FORUM_AUTO_ADD", helpForumSyncEnabled)
	ticketsWebsiteURL := getenvFirst("http://openpak-website:20010", "PAKKA_TICKETS_WEBSITE_URL", "PAKKA_DISCORD_GATE_URL")
	ticketsWebsiteKey := strings.TrimSpace(getenvFirst("", "PAKKA_TICKETS_WEBSITE_KEY", "PAKKA_DISCORD_GATE_KEY"))
	ticketsIngestKey := strings.TrimSpace(getenvFirst(ticketsWebsiteKey, "PAKKA_TICKETS_INGEST_KEY"))
	sfS1URL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S1_URL")), "/")
	sfS1JuddURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S1_JUDD_URL")), "/")
	sfS1PubURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S1_PUBLISH_URL")), "/")
	sfS2URL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S2_URL")), "/")
	sfS2PubURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S2_PUBLISH_URL")), "/")
	sfS3URL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S3_URL")), "/")
	sfDefaultEnabled := sfS1URL != "" || sfS1JuddURL != "" || sfS1PubURL != "" || sfS2URL != "" || sfS2PubURL != "" || sfS3URL != ""
	sfEnabled := getenvBool("PAKKA_SPLATFEST_ENABLED", sfDefaultEnabled)
	mk8URL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_MK8_URL")), "/")
	mk8dURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_MK8D_URL")), "/")
	armsURL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_ARMS_URL")), "/")
	bcatURL := strings.TrimRight(strings.TrimSpace(getenvFirst(sfS2PubURL, "PAKKA_BCAT_URL")), "/")
	bcatKey := strings.TrimSpace(getenvFirst(os.Getenv("PAKKA_SPLATFEST_S2_PUBLISH_KEY"), "PAKKA_BCAT_ADMIN_KEY"))
	t99URL := strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_T99_URL")), "/")
	evDefaultEnabled := mk8URL != "" || mk8dURL != "" || armsURL != "" || bcatURL != "" || t99URL != "" || sfS3URL != ""
	evEnabled := getenvBool("PAKKA_EVENTS_ENABLED", evDefaultEnabled)
	return Config{
		Addr:                      getenv("PAKKA_ADDR", "127.0.0.1:24800"),
		DNSHost:                   getenv("PAKKA_DNS_HOST", "localhost"),
		TCPAddr:                   os.Getenv("PAKKA_TCP_ADDR"),
		HealthURL:                 os.Getenv("PAKKA_HEALTH_URL"),
		CheckTimeout:              getenvDuration("PAKKA_CHECK_TIMEOUT", 5*time.Second),
		MaxRuns:                   getenvInt("PAKKA_MAX_RUNS", 4),
		AgyEnabled:                agyEnabled,
		AgyBin:                    getenv("PAKKA_AGY_BIN", "agy"),
		AgyModel:                  agyModel,
		AgyEffort:                 agyEffort,
		AgyMonitorModel:           agyMonitorModel,
		AgyMonitorEffort:          agyMonitorEffort,
		AgyDecisionModel:          agyDecisionModel,
		AgyDecisionEffort:         agyDecisionEffort,
		AgyTriageModel:            agyTriageModel,
		AgyTriageEffort:           agyTriageEffort,
		AgyProvider:               agyProvider,
		AgyGeminiAPIKey:           agyGeminiKey,
		AgyWorkDir:                strings.TrimSpace(os.Getenv("PAKKA_AGY_WORKDIR")),
		AgyMaxConcurrent:          getenvInt("PAKKA_AGY_MAX_CONCURRENT", 8),
		AgyTimeout:                getenvDuration("PAKKA_AGY_TIMEOUT", 120*time.Second),
		ModAllChannels:            getenvBool("PAKKA_MOD_ALL_CHANNELS", false),
		DiscordPublicSupport:      getenvBool("PAKKA_DISCORD_PUBLIC_SUPPORT", false),
		ModMonitorEnabled:         getenvBool("PAKKA_MOD_MONITOR", modMonitorDefault),
		ModReviewChannel:          modReviewChannel,
		ModChannels:               splitCSV(os.Getenv("PAKKA_MOD_CHANNELS")),
		ModCooldown:               getenvDuration("PAKKA_MOD_COOLDOWN", 5*time.Minute),
		ModMinSeverity:            strings.ToLower(getenv("PAKKA_MOD_MIN_SEVERITY", "low")),
		ModIngestKey:              strings.TrimSpace(os.Getenv("PAKKA_MOD_INGEST_KEY")),
		InvestigateSteps:          getenvInt("PAKKA_INVESTIGATE_STEPS", 5),
		DiscordToken:              os.Getenv("PAKKA_DISCORD_TOKEN"),
		DiscordGuilds:             splitCSV(os.Getenv("PAKKA_DISCORD_GUILDS")),
		DiscordPrefix:             getenv("PAKKA_DISCORD_PREFIX", "!pakka"),
		DiscordGateway:            getenvBool("PAKKA_DISCORD_GATEWAY", true),
		DiscordStickyChannels:     splitCSV(os.Getenv("PAKKA_DISCORD_STICKY_CHANNELS")),
		DiscordChannels:           splitCSV(os.Getenv("PAKKA_DISCORD_CHANNELS")),
		DiscordOpsChannels:        splitCSV(os.Getenv("PAKKA_DISCORD_OPS_CHANNELS")),
		DiscordStaffGuild:         strings.TrimSpace(os.Getenv("PAKKA_MOD_GUILD")),
		DiscordModRoles:           splitCSV(os.Getenv("PAKKA_DISCORD_MOD_ROLES")),
		DiscordStatusChannel:      os.Getenv("PAKKA_DISCORD_STATUS_CHANNEL"),
		DiscordWelcomeChannel:     os.Getenv("PAKKA_DISCORD_WELCOME_CHANNEL"),
		DiscordWelcomeInterval:    getenvDuration("PAKKA_DISCORD_WELCOME_INTERVAL", 15*time.Minute),
		StatusTargetsRaw:          os.Getenv("PAKKA_STATUS_TARGETS"),
		StatusInterval:            getenvDuration("PAKKA_STATUS_INTERVAL", time.Minute),
		SupportSetupChannel:       supportSetupChannel,
		SupportHelpChannels:       supportHelpChannels,
		SupportConnectionChannel:  os.Getenv("PAKKA_DISCORD_CONNECTION_CHANNEL"),
		SupportBugChannel:         supportBugChannel,
		SuggestionsForum:          strings.TrimSpace(os.Getenv("PAKKA_DISCORD_SUGGESTIONS_FORUM")),
		BugBridgeKey:              os.Getenv("PAKKA_BUG_BRIDGE_KEY"),
		DiscordTriageEnabled:      getenvBool("PAKKA_DISCORD_TRIAGE", discordTriageDefault),
		TriageCooldown:            getenvDuration("PAKKA_TRIAGE_COOLDOWN", 2*time.Minute),
		CommunityURL:              communityURL,
		CommunityPublishKey:       communityPublishKey,
		HelpForumSyncEnabled:      helpForumSyncEnabled,
		HelpForumAutoAdd:          helpForumAutoAdd,
		HelpForumSyncInterval:     getenvDuration("PAKKA_HELP_FORUM_SYNC_INTERVAL", 15*time.Minute),
		GuidesMediaBaseURL:        strings.TrimRight(getenv("PAKKA_GUIDES_MEDIA_URL", "https://openpak.org/media/guides"), "/"),
		T3WebhookURL:              strings.TrimSpace(os.Getenv("PAKKA_T3_WEBHOOK_URL")),
		T3FollowupWebhookURL:      strings.TrimSpace(os.Getenv("PAKKA_T3_FOLLOWUP_WEBHOOK_URL")),
		T3WebhookSecret:           strings.TrimSpace(os.Getenv("PAKKA_T3_WEBHOOK_SECRET")),
		DiscordTicketsForum:       strings.TrimSpace(os.Getenv("PAKKA_DISCORD_TICKETS_FORUM")),
		DiscordTicketPanelChannel: strings.TrimSpace(os.Getenv("PAKKA_DISCORD_TICKET_PANEL_CHANNEL")),
		TicketsWebsiteURL:         ticketsWebsiteURL,
		TicketsWebsiteKey:         ticketsWebsiteKey,
		TicketsAutoResolve:        getenvBool("PAKKA_TICKETS_AUTO_RESOLVE", true),
		TicketsPublicURL:          getenv("PAKKA_TICKETS_PUBLIC_URL", "https://openpak.org"),
		TicketsIngestKey:          ticketsIngestKey,
		ReportSnapshot:            os.Getenv("PAKKA_FLUXER_REPORT_SNAPSHOT"),
		LogModChannel:             logModChannel,
		LogOpsChannel:             os.Getenv("PAKKA_DISCORD_OPS_ALERTS_CHANNEL"),
		LogWatchUnits:             splitCSVDefault(os.Getenv("PAKKA_LOG_WATCH_UNITS"), "openpak-*"),
		EshopAPIBase:              os.Getenv("PAKKA_ESHOP_API_BASE"),
		EshopInternalKey:          os.Getenv("PAKKA_ESHOP_INTERNAL_KEY"),
		EshopSources:              os.Getenv("PAKKA_ESHOP_SOURCES"),
		EshopInterval:             getenvDuration("PAKKA_ESHOP_INTERVAL", time.Hour),
		GitHubToken:               getenvFirst("", "PAKKA_GITHUB_TOKEN", "GITHUB_TOKEN"),
		EshopSyncCommand:          os.Getenv("PAKKA_ESHOP_SYNC_COMMAND"),
		EshopSyncTimeout:          getenvDuration("PAKKA_ESHOP_SYNC_TIMEOUT", 2*time.Hour),
		EshopSyncCooldown:         getenvDuration("PAKKA_ESHOP_SYNC_COOLDOWN", 6*time.Hour),
		AlertsChannel:             os.Getenv("PAKKA_DISCORD_ALERTS_CHANNEL"),
		EshopAnnounceChannel:      os.Getenv("PAKKA_DISCORD_ANNOUNCE_CHANNEL"),
		EshopDigestInterval:       getenvDuration("PAKKA_ESHOP_DIGEST_INTERVAL", 168*time.Hour),
		EshopBrokenAfter:          getenvDuration("PAKKA_ESHOP_BROKEN_AFTER", 168*time.Hour),
		ShopConsoles:              getenv("PAKKA_SHOP_CONSOLES", "switch"),
		ShopCoreURL:               os.Getenv("PAKKA_SHOP_CORE_URL"),
		ShopCoreKey:               os.Getenv("PAKKA_SHOP_CORE_KEY"),
		SplatfestEnabled:          sfEnabled,
		SplatfestInterval:         getenvDuration("PAKKA_SPLATFEST_INTERVAL", 5*time.Minute),
		SplatfestS1URL:            sfS1URL,
		SplatfestS1JuddURL:        sfS1JuddURL,
		SplatfestS1JuddKey:        strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S1_JUDD_KEY")),
		SplatfestS1PublishURL:     sfS1PubURL,
		SplatfestS1PublishKey:     strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S1_PUBLISH_KEY")),
		SplatfestS2URL:            sfS2URL,
		SplatfestS2PublishURL:     sfS2PubURL,
		SplatfestS2PublishKey:     strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S2_PUBLISH_KEY")),
		SplatfestS2InternalKey:    strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S2_INTERNAL_KEY")),
		SplatfestS3URL:            sfS3URL,
		SplatfestS3AdminKey:       strings.TrimSpace(os.Getenv("PAKKA_SPLATFEST_S3_ADMIN_KEY")),
		RewardsURL:                strings.TrimRight(strings.TrimSpace(os.Getenv("PAKKA_REWARDS_URL")), "/"),
		RewardsAdminKey:           strings.TrimSpace(os.Getenv("PAKKA_REWARDS_ADMIN_KEY")),
		SplatfestCommunityS1:      getenv("PAKKA_SPLATFEST_COMMUNITY_S1", "Splatoon"),
		SplatfestCommunityS2:      getenv("PAKKA_SPLATFEST_COMMUNITY_S2", "Splatoon 2"),
		SplatfestCommunityS3:      getenv("PAKKA_SPLATFEST_COMMUNITY_S3", "Splatoon 3"),
		EventsEnabled:             evEnabled,
		EventsInterval:            getenvDuration("PAKKA_EVENTS_INTERVAL", 5*time.Minute),
		MK8URL:                    mk8URL,
		MK8AdminKey:               strings.TrimSpace(os.Getenv("PAKKA_MK8_ADMIN_KEY")),
		MK8DURL:                   mk8dURL,
		MK8DAdminKey:              strings.TrimSpace(os.Getenv("PAKKA_MK8D_ADMIN_KEY")),
		ArmsURL:                   armsURL,
		ArmsAdminKey:              strings.TrimSpace(os.Getenv("PAKKA_ARMS_ADMIN_KEY")),
		BCATURL:                   bcatURL,
		BCATAdminKey:              bcatKey,
		T99URL:                    t99URL,
		T99InternalKey:            strings.TrimSpace(os.Getenv("PAKKA_T99_INTERNAL_KEY")),
		NXBaasURL:                 strings.TrimRight(strings.TrimSpace(getenvFirst("", "PAKKA_NXBAAS_URL", "PAKKA_ESHOP_API_BASE")), "/"),
		NXBaasInternalKey:         strings.TrimSpace(getenvFirst("", "PAKKA_NXBAAS_INTERNAL_KEY", "PAKKA_ESHOP_INTERNAL_KEY")),
		OfficialEventsInterval:    getenvDuration("PAKKA_OFFICIAL_EVENTS_INTERVAL", 5*time.Minute),
		StateDir:                  os.Getenv("PAKKA_STATE_DIR"),
		MatchmakingChannel:        os.Getenv("PAKKA_DISCORD_MATCHMAKING_CHANNEL"),
		MatchmakingMaxAge:         getenvDuration("PAKKA_MATCHMAKING_MAX_AGE", 24*time.Hour),
		StatusDownAfter:           getenvInt("PAKKA_STATUS_DOWN_AFTER", 3),
		StatusDependsRaw:          os.Getenv("PAKKA_STATUS_DEPENDS"),
		NewsAdminBase:             getenv("PAKKA_NEWS_ADMIN_BASE", "http://openpak-news-experiment:20043"),
		NewsAdminKey:              os.Getenv("PAKKA_NEWS_ADMIN_KEY"),
		ReleaseWatch:              os.Getenv("PAKKA_RELEASE_WATCH"),
		ReleaseStaleAfter:         getenvDuration("PAKKA_RELEASE_STALE_AFTER", 72*time.Hour),
		CommunityReleases:         os.Getenv("PAKKA_COMMUNITY_RELEASES"),
		CommunityReleasesInterval: getenvDuration("PAKKA_COMMUNITY_RELEASES_INTERVAL", time.Hour),
	}
}

func splitCSV(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func splitCSVDefault(v, def string) []string {
	if out := splitCSV(v); len(out) > 0 {
		return out
	}
	return splitCSV(def)
}

func getenvBool(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return def
}

func getenvDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func getenvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}
