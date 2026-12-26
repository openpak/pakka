package config

import (
	"testing"
	"time"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"PAKKA_MOD_ALL_CHANNELS", "PAKKA_DISCORD_PUBLIC_SUPPORT",
		"PAKKA_ADDR", "PAKKA_DNS_HOST", "PAKKA_TCP_ADDR", "PAKKA_HEALTH_URL",
		"PAKKA_CHECK_TIMEOUT", "PAKKA_MAX_RUNS",
		"PAKKA_AGY_ENABLED", "PAKKA_AGY_BIN", "PAKKA_AGY_MODEL", "PAKKA_AGY_EFFORT",
		"PAKKA_AGY_MONITOR_MODEL", "PAKKA_AGY_MONITOR_EFFORT",
		"PAKKA_AGY_DECISION_MODEL", "PAKKA_AGY_DECISION_EFFORT",
		"PAKKA_AGY_TRIAGE_MODEL", "PAKKA_AGY_TRIAGE_EFFORT",
		"PAKKA_AGY_PROVIDER", "PAKKA_AGY_GEMINI_API_KEY", "PAKKA_AGY_WORKDIR", "PAKKA_AGY_TIMEOUT",
		"PAKKA_MOD_MONITOR", "PAKKA_DISCORD_MOD_REVIEW_CHANNEL", "PAKKA_MOD_CHANNELS",
		"PAKKA_MOD_COOLDOWN", "PAKKA_MOD_MIN_SEVERITY", "PAKKA_MOD_INGEST_KEY",
		"PAKKA_INVESTIGATE_STEPS",
		"PAKKA_DISCORD_TOKEN", "PAKKA_DISCORD_GUILDS", "PAKKA_DISCORD_PREFIX",
		"PAKKA_DISCORD_CHANNELS", "PAKKA_DISCORD_OPS_CHANNELS",
		"PAKKA_DISCORD_MOD_ROLES",
		"PAKKA_DISCORD_STATUS_CHANNEL", "PAKKA_DISCORD_WELCOME_CHANNEL",
		"PAKKA_DISCORD_WELCOME_INTERVAL", "PAKKA_STATUS_TARGETS", "PAKKA_STATUS_INTERVAL",
		"PAKKA_DISCORD_SETUP_CHANNEL", "PAKKA_DISCORD_HELP_CHANNELS", "PAKKA_DISCORD_CONNECTION_CHANNEL",
		"PAKKA_DISCORD_BUG_CHANNEL", "PAKKA_DISCORD_TRIAGE", "PAKKA_TRIAGE_COOLDOWN",
		"PAKKA_T3_WEBHOOK_URL", "PAKKA_T3_FOLLOWUP_WEBHOOK_URL", "PAKKA_T3_WEBHOOK_SECRET",
		"PAKKA_DISCORD_MODLOG_CHANNEL", "PAKKA_DISCORD_OPS_ALERTS_CHANNEL",
		"PAKKA_LOG_WATCH_UNITS", "PAKKA_DISCORD_GATEWAY",
		"PAKKA_ESHOP_API_BASE", "PAKKA_ESHOP_INTERNAL_KEY", "PAKKA_ESHOP_SOURCES",
		"PAKKA_ESHOP_INTERVAL", "PAKKA_GITHUB_TOKEN", "GITHUB_TOKEN",
		"PAKKA_ESHOP_SYNC_COMMAND", "PAKKA_ESHOP_SYNC_TIMEOUT", "PAKKA_ESHOP_SYNC_COOLDOWN",
		"PAKKA_DISCORD_ALERTS_CHANNEL", "PAKKA_DISCORD_ANNOUNCE_CHANNEL",
		"PAKKA_ESHOP_DIGEST_INTERVAL", "PAKKA_ESHOP_BROKEN_AFTER", "PAKKA_STATE_DIR",
		"PAKKA_DISCORD_MATCHMAKING_CHANNEL", "PAKKA_MATCHMAKING_MAX_AGE",
		"PAKKA_STATUS_DOWN_AFTER", "PAKKA_STATUS_DEPENDS",
		"PAKKA_NEWS_ADMIN_BASE", "PAKKA_NEWS_ADMIN_KEY",
		"PAKKA_RELEASE_WATCH", "PAKKA_RELEASE_STALE_AFTER",
		"PAKKA_COMMUNITY_RELEASES", "PAKKA_COMMUNITY_RELEASES_INTERVAL",
		"PAKKA_SPLATFEST_ENABLED", "PAKKA_SPLATFEST_INTERVAL",
		"PAKKA_SPLATFEST_S1_URL", "PAKKA_SPLATFEST_S1_JUDD_URL",
		"PAKKA_SPLATFEST_S1_PUBLISH_URL", "PAKKA_SPLATFEST_S1_PUBLISH_KEY",
		"PAKKA_SPLATFEST_S2_URL", "PAKKA_SPLATFEST_S3_URL", "PAKKA_SPLATFEST_S3_ADMIN_KEY",
		"PAKKA_SPLATFEST_COMMUNITY_S1", "PAKKA_SPLATFEST_COMMUNITY_S2", "PAKKA_SPLATFEST_COMMUNITY_S3",
	} {
		t.Setenv(key, "")
	}
}

func TestDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.Addr != "127.0.0.1:24800" {
		t.Errorf("Addr = %q", cfg.Addr)
	}
	if cfg.DNSHost != "localhost" {
		t.Errorf("DNSHost = %q", cfg.DNSHost)
	}
	if cfg.TCPAddr != "" || cfg.HealthURL != "" {
		t.Errorf("targets = %q/%q, want empty (skipped)", cfg.TCPAddr, cfg.HealthURL)
	}
	if cfg.CheckTimeout != 5*time.Second {
		t.Errorf("CheckTimeout = %s", cfg.CheckTimeout)
	}
	if cfg.MaxRuns != 4 {
		t.Errorf("MaxRuns = %d", cfg.MaxRuns)
	}
	if cfg.AgyEnabled {
		t.Errorf("AgyEnabled set by default")
	}
	if cfg.AgyBin != "agy" {
		t.Errorf("AgyBin = %q", cfg.AgyBin)
	}
	if cfg.AgyModel != "" || cfg.AgyMonitorModel != "" || cfg.AgyDecisionModel != "" {
		t.Errorf("models should default empty (use agy default): %q/%q/%q", cfg.AgyModel, cfg.AgyMonitorModel, cfg.AgyDecisionModel)
	}
	if cfg.AgyTimeout != 120*time.Second {
		t.Errorf("AgyTimeout = %s", cfg.AgyTimeout)
	}
	if cfg.ModMonitorEnabled {
		t.Errorf("ModMonitorEnabled should default false without agy + review channel")
	}
	if cfg.ModCooldown != 5*time.Minute || cfg.ModMinSeverity != "low" {
		t.Errorf("mod defaults = %s/%q", cfg.ModCooldown, cfg.ModMinSeverity)
	}
	if cfg.InvestigateSteps != 5 {
		t.Errorf("InvestigateSteps = %d", cfg.InvestigateSteps)
	}
	if !cfg.DiscordGateway {
		t.Error("DiscordGateway should default true")
	}
}

func TestGatewayFlag(t *testing.T) {
	clearEnv(t)
	for value, want := range map[string]bool{"false": false, "0": false, "no": false, "true": true, "1": true, "bogus": true} {
		t.Setenv("PAKKA_DISCORD_GATEWAY", value)
		if got := Load().DiscordGateway; got != want {
			t.Errorf("%q -> %v, want %v", value, got, want)
		}
	}
}

func TestOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("PAKKA_ADDR", "0.0.0.0:24000")
	t.Setenv("PAKKA_DNS_HOST", "example.invalid")
	t.Setenv("PAKKA_TCP_ADDR", "192.0.2.1:443")
	t.Setenv("PAKKA_HEALTH_URL", "https://example.invalid/health")
	t.Setenv("PAKKA_CHECK_TIMEOUT", "2s")
	t.Setenv("PAKKA_MAX_RUNS", "2")
	t.Setenv("PAKKA_AGY_ENABLED", "true")
	t.Setenv("PAKKA_AGY_BIN", "/usr/local/bin/agy")
	t.Setenv("PAKKA_AGY_MODEL", "gemini-4-carbon-medium")
	t.Setenv("PAKKA_AGY_MONITOR_MODEL", "gemini-4-hydrogen-low")
	t.Setenv("PAKKA_AGY_DECISION_MODEL", "gemini-4-neon-high")
	t.Setenv("PAKKA_AGY_DECISION_EFFORT", "high")
	t.Setenv("PAKKA_INVESTIGATE_STEPS", "3")
	cfg := Load()
	if cfg.Addr != "0.0.0.0:24000" || cfg.DNSHost != "example.invalid" ||
		cfg.TCPAddr != "192.0.2.1:443" || cfg.HealthURL != "https://example.invalid/health" {
		t.Errorf("overrides not applied: %+v", cfg)
	}
	if cfg.CheckTimeout != 2*time.Second || cfg.MaxRuns != 2 {
		t.Errorf("numeric overrides not applied: %+v", cfg)
	}
	if !cfg.AgyEnabled || cfg.AgyBin != "/usr/local/bin/agy" ||
		cfg.AgyModel != "gemini-4-carbon-medium" ||
		cfg.AgyMonitorModel != "gemini-4-hydrogen-low" ||
		cfg.AgyDecisionModel != "gemini-4-neon-high" ||
		cfg.AgyDecisionEffort != "high" ||
		cfg.InvestigateSteps != 3 {
		t.Errorf("agy overrides not applied: %+v", cfg)
	}
}

func TestAgyTierInheritanceAndModDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("PAKKA_AGY_MODEL", "gemini-4-carbon-medium")
	t.Setenv("PAKKA_AGY_EFFORT", "medium")
	t.Setenv("PAKKA_DISCORD_MODLOG_CHANNEL", "mod1")
	cfg := Load()
	if !cfg.AgyEnabled {
		t.Error("setting PAKKA_AGY_MODEL should enable agy")
	}
	if cfg.AgyMonitorModel != "gemini-4-carbon-medium" || cfg.AgyDecisionModel != "gemini-4-carbon-medium" {
		t.Errorf("tiers did not inherit base model: %q / %q", cfg.AgyMonitorModel, cfg.AgyDecisionModel)
	}
	if !cfg.ModMonitorEnabled || cfg.ModReviewChannel != "mod1" {
		t.Errorf("mod monitor should default on when agy+modlog set: %v / %q", cfg.ModMonitorEnabled, cfg.ModReviewChannel)
	}
	if cfg.AgyTriageModel != "gemini-4-carbon-medium" || cfg.AgyTriageEffort != "medium" {
		t.Errorf("triage did not inherit decision model: %q / %q", cfg.AgyTriageModel, cfg.AgyTriageEffort)
	}
	if cfg.DiscordTriageEnabled {
		t.Error("triage should default false when no help/bug channel is set")
	}
	t.Setenv("PAKKA_DISCORD_SETUP_CHANNEL", "help1")
	t.Setenv("PAKKA_DISCORD_HELP_CHANNELS", "ajuda1=pt,ayuda1=es")
	if cfg := Load(); !cfg.DiscordTriageEnabled || cfg.TriageCooldown != 2*time.Minute || len(cfg.SupportHelpChannels) != 2 {
		t.Errorf("triage should default on when agy+help channels set: %v / %s / %v", cfg.DiscordTriageEnabled, cfg.TriageCooldown, cfg.SupportHelpChannels)
	}
	t.Setenv("PAKKA_AGY_TRIAGE_MODEL", "gemini-4-neon-medium")
	t.Setenv("PAKKA_TRIAGE_COOLDOWN", "90s")
	t.Setenv("PAKKA_T3_WEBHOOK_URL", "https://relay.t3.codes/v1/hooks/example")
	t.Setenv("PAKKA_T3_FOLLOWUP_WEBHOOK_URL", "https://relay.t3.codes/v1/hooks/followup")
	t.Setenv("PAKKA_T3_WEBHOOK_SECRET", "s3cr3t")
	if cfg := Load(); cfg.AgyTriageModel != "gemini-4-neon-medium" || cfg.TriageCooldown != 90*time.Second ||
		cfg.T3WebhookURL != "https://relay.t3.codes/v1/hooks/example" ||
		cfg.T3FollowupWebhookURL != "https://relay.t3.codes/v1/hooks/followup" ||
		cfg.T3WebhookSecret != "s3cr3t" {
		t.Errorf("triage overrides not applied: %q / %s / %q / %q", cfg.AgyTriageModel, cfg.TriageCooldown, cfg.T3WebhookURL, cfg.T3FollowupWebhookURL)
	}
	t.Setenv("PAKKA_DISCORD_TRIAGE", "false")
	if cfg := Load(); cfg.DiscordTriageEnabled {
		t.Error("explicit PAKKA_DISCORD_TRIAGE=false must win")
	}
	t.Setenv("PAKKA_AGY_ENABLED", "false")
	if cfg := Load(); cfg.AgyEnabled {
		t.Error("explicit PAKKA_AGY_ENABLED=false must win")
	}
}

func TestEshopDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.EshopAPIBase != "" || cfg.AlertsChannel != "" || cfg.EshopAnnounceChannel != "" {
		t.Errorf("eshop enabled by default: %+v", cfg)
	}
	if cfg.EshopInterval != time.Hour || cfg.EshopSyncTimeout != 2*time.Hour || cfg.EshopSyncCooldown != 6*time.Hour {
		t.Errorf("eshop durations = %s/%s/%s", cfg.EshopInterval, cfg.EshopSyncTimeout, cfg.EshopSyncCooldown)
	}
	if cfg.EshopDigestInterval != 168*time.Hour || cfg.EshopBrokenAfter != 168*time.Hour {
		t.Errorf("eshop digest/broken = %s/%s", cfg.EshopDigestInterval, cfg.EshopBrokenAfter)
	}
	if cfg.StateDir != "" {
		t.Errorf("StateDir = %q, want empty", cfg.StateDir)
	}
}

func TestEshopOverrides(t *testing.T) {
	clearEnv(t)
	t.Setenv("PAKKA_ESHOP_API_BASE", "http://shop:20070")
	t.Setenv("PAKKA_ESHOP_INTERNAL_KEY", "k")
	t.Setenv("PAKKA_ESHOP_INTERVAL", "30m")
	t.Setenv("GITHUB_TOKEN", "gh")
	t.Setenv("PAKKA_ESHOP_SYNC_COMMAND", "./run-hb.sh sync")
	t.Setenv("PAKKA_DISCORD_ALERTS_CHANNEL", "staff1")
	t.Setenv("PAKKA_DISCORD_ANNOUNCE_CHANNEL", "public1")
	t.Setenv("PAKKA_ESHOP_DIGEST_INTERVAL", "24h")
	t.Setenv("PAKKA_ESHOP_BROKEN_AFTER", "48h")
	t.Setenv("PAKKA_STATE_DIR", "/data")
	cfg := Load()
	if cfg.EshopAPIBase != "http://shop:20070" || cfg.EshopInternalKey != "k" {
		t.Errorf("eshop api not applied: %+v", cfg)
	}
	if cfg.EshopDigestInterval != 24*time.Hour || cfg.EshopBrokenAfter != 48*time.Hour || cfg.StateDir != "/data" {
		t.Errorf("eshop digest/broken/state not applied: %+v", cfg)
	}
	if cfg.EshopInterval != 30*time.Minute || cfg.GitHubToken != "gh" || cfg.EshopSyncCommand != "./run-hb.sh sync" {
		t.Errorf("eshop overrides not applied: %+v", cfg)
	}
	if cfg.AlertsChannel != "staff1" || cfg.EshopAnnounceChannel != "public1" {
		t.Errorf("eshop channels not applied: %+v", cfg)
	}
	t.Setenv("PAKKA_GITHUB_TOKEN", "pk")
	if cfg := Load(); cfg.GitHubToken != "pk" {
		t.Errorf("PAKKA_ prefix should win for github token: %+v", cfg)
	}
}

func TestCommunityDefaults(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.MatchmakingChannel != "" {
		t.Errorf("MatchmakingChannel = %q, want empty", cfg.MatchmakingChannel)
	}
	if cfg.MatchmakingMaxAge != 24*time.Hour {
		t.Errorf("MatchmakingMaxAge = %s", cfg.MatchmakingMaxAge)
	}
	t.Setenv("PAKKA_DISCORD_MATCHMAKING_CHANNEL", "match1")
	t.Setenv("PAKKA_MATCHMAKING_MAX_AGE", "12h")
	cfg = Load()
	if cfg.MatchmakingChannel != "match1" || cfg.MatchmakingMaxAge != 12*time.Hour {
		t.Errorf("matchmaking overrides not applied: %+v", cfg)
	}
}

func TestStatusTuning(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.StatusDownAfter != 3 || cfg.StatusDependsRaw != "" {
		t.Errorf("status tuning = %d/%q", cfg.StatusDownAfter, cfg.StatusDependsRaw)
	}
	t.Setenv("PAKKA_STATUS_DOWN_AFTER", "1")
	t.Setenv("PAKKA_STATUS_DEPENDS", "a=b")
	cfg = Load()
	if cfg.StatusDownAfter != 1 || cfg.StatusDependsRaw != "a=b" {
		t.Errorf("status tuning not applied: %+v", cfg)
	}
}

func TestNewsReleases(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.NewsAdminBase != "http://openpak-news-experiment:20043" || cfg.NewsAdminKey != "" {
		t.Errorf("news admin = %q/%q", cfg.NewsAdminBase, cfg.NewsAdminKey)
	}
	if cfg.ReleaseWatch != "" || cfg.ReleaseStaleAfter != 72*time.Hour {
		t.Errorf("release watch = %q/%s", cfg.ReleaseWatch, cfg.ReleaseStaleAfter)
	}
	if cfg.CommunityReleases != "" || cfg.CommunityReleasesInterval != time.Hour {
		t.Errorf("community releases = %q/%s", cfg.CommunityReleases, cfg.CommunityReleasesInterval)
	}
	t.Setenv("PAKKA_NEWS_ADMIN_BASE", "http://news:1")
	t.Setenv("PAKKA_NEWS_ADMIN_KEY", "k")
	t.Setenv("PAKKA_RELEASE_WATCH", "pakka,news")
	t.Setenv("PAKKA_RELEASE_STALE_AFTER", "24h")
	t.Setenv("PAKKA_COMMUNITY_RELEASES", "off")
	t.Setenv("PAKKA_COMMUNITY_RELEASES_INTERVAL", "30m")
	cfg = Load()
	if cfg.NewsAdminBase != "http://news:1" || cfg.NewsAdminKey != "k" {
		t.Errorf("news admin not applied: %+v", cfg)
	}
	if cfg.ReleaseWatch != "pakka,news" || cfg.ReleaseStaleAfter != 24*time.Hour {
		t.Errorf("release watch not applied: %+v", cfg)
	}
	if cfg.CommunityReleases != "off" || cfg.CommunityReleasesInterval != 30*time.Minute {
		t.Errorf("community releases not applied: %+v", cfg)
	}
}

func TestBadValuesFallBack(t *testing.T) {
	clearEnv(t)
	t.Setenv("PAKKA_CHECK_TIMEOUT", "nope")
	t.Setenv("PAKKA_MAX_RUNS", "-3")
	t.Setenv("PAKKA_INVESTIGATE_STEPS", "0")
	cfg := Load()
	if cfg.CheckTimeout != 5*time.Second {
		t.Errorf("CheckTimeout = %s, want default", cfg.CheckTimeout)
	}
	if cfg.MaxRuns != 4 {
		t.Errorf("MaxRuns = %d, want default", cfg.MaxRuns)
	}
	if cfg.InvestigateSteps != 5 {
		t.Errorf("InvestigateSteps = %d, want default", cfg.InvestigateSteps)
	}
}

func TestSplatfestConfig(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.SplatfestEnabled || cfg.SplatfestInterval != 5*time.Minute {
		t.Fatalf("default splatfest: %+v", cfg)
	}
	if cfg.SplatfestCommunityS1 != "Splatoon" || cfg.SplatfestCommunityS2 != "Splatoon 2" || cfg.SplatfestCommunityS3 != "Splatoon 3" {
		t.Fatalf("communities: %q/%q/%q", cfg.SplatfestCommunityS1, cfg.SplatfestCommunityS2, cfg.SplatfestCommunityS3)
	}
	t.Setenv("PAKKA_SPLATFEST_S1_URL", "http://openpak-splatnet:8080/")
	t.Setenv("PAKKA_SPLATFEST_S1_JUDD_KEY", "juddkey")
	t.Setenv("PAKKA_SPLATFEST_S1_PUBLISH_KEY", "s1key")
	t.Setenv("PAKKA_SPLATFEST_S2_PUBLISH_URL", "http://openpak-bcat:22350/")
	t.Setenv("PAKKA_SPLATFEST_S2_PUBLISH_KEY", "s2pubkey")
	t.Setenv("PAKKA_SPLATFEST_S2_INTERNAL_KEY", "s2intkey")
	t.Setenv("PAKKA_REWARDS_URL", "http://openpak-rewards:20180/")
	t.Setenv("PAKKA_REWARDS_ADMIN_KEY", "rwadmin")
	t.Setenv("PAKKA_SPLATFEST_INTERVAL", "2m")
	t.Setenv("PAKKA_SPLATFEST_COMMUNITY_S1", "Splatoon Wii U")
	cfg = Load()
	if !cfg.SplatfestEnabled || cfg.SplatfestS1URL != "http://openpak-splatnet:8080" || cfg.SplatfestS1JuddKey != "juddkey" ||
		cfg.SplatfestS1PublishKey != "s1key" || cfg.SplatfestS2PublishURL != "http://openpak-bcat:22350" ||
		cfg.SplatfestS2PublishKey != "s2pubkey" || cfg.SplatfestS2InternalKey != "s2intkey" ||
		cfg.RewardsURL != "http://openpak-rewards:20180" || cfg.RewardsAdminKey != "rwadmin" ||
		cfg.SplatfestInterval != 2*time.Minute || cfg.SplatfestCommunityS1 != "Splatoon Wii U" {
		t.Fatalf("overrides: %+v", cfg)
	}
	t.Setenv("PAKKA_SPLATFEST_ENABLED", "false")
	if cfg := Load(); cfg.SplatfestEnabled {
		t.Fatal("explicit PAKKA_SPLATFEST_ENABLED=false must win")
	}
}

func TestEventsConfig(t *testing.T) {
	clearEnv(t)
	cfg := Load()
	if cfg.EventsEnabled || cfg.EventsInterval != 5*time.Minute {
		t.Fatalf("default events: %+v", cfg)
	}
	t.Setenv("PAKKA_SPLATFEST_S2_PUBLISH_URL", "http://openpak-bcat:20044/")
	t.Setenv("PAKKA_SPLATFEST_S2_PUBLISH_KEY", "s2key")
	t.Setenv("PAKKA_MK8_URL", "http://host.containers.internal:22853/")
	t.Setenv("PAKKA_MK8_ADMIN_KEY", "mk8k")
	t.Setenv("PAKKA_MK8D_URL", "http://host.containers.internal:22854/")
	t.Setenv("PAKKA_MK8D_ADMIN_KEY", "mk8dk")
	t.Setenv("PAKKA_ARMS_URL", "http://host.containers.internal:22142/")
	t.Setenv("PAKKA_ARMS_ADMIN_KEY", "armsk")
	t.Setenv("PAKKA_T99_URL", "http://host.containers.internal:23152/")
	t.Setenv("PAKKA_T99_INTERNAL_KEY", "t99k")
	t.Setenv("PAKKA_EVENTS_INTERVAL", "3m")
	cfg = Load()
	if !cfg.EventsEnabled || cfg.EventsInterval != 3*time.Minute ||
		cfg.MK8URL != "http://host.containers.internal:22853" || cfg.MK8AdminKey != "mk8k" ||
		cfg.MK8DURL != "http://host.containers.internal:22854" || cfg.MK8DAdminKey != "mk8dk" ||
		cfg.ArmsURL != "http://host.containers.internal:22142" || cfg.ArmsAdminKey != "armsk" ||
		cfg.BCATURL != "http://openpak-bcat:20044" || cfg.BCATAdminKey != "s2key" ||
		cfg.T99URL != "http://host.containers.internal:23152" || cfg.T99InternalKey != "t99k" {
		t.Fatalf("events overrides/fallback: %+v", cfg)
	}
	t.Setenv("PAKKA_BCAT_URL", "http://custom-bcat:20044/")
	t.Setenv("PAKKA_BCAT_ADMIN_KEY", "custombcat")
	t.Setenv("PAKKA_EVENTS_ENABLED", "false")
	cfg = Load()
	if cfg.EventsEnabled || cfg.BCATURL != "http://custom-bcat:20044" || cfg.BCATAdminKey != "custombcat" {
		t.Fatalf("explicit bcat & disable: %+v", cfg)
	}
}

func TestDiscordSupportAndModerationFlags(t *testing.T) {
	clearEnv(t)
	if c := Load(); c.DiscordPublicSupport || c.ModAllChannels {
		t.Fatal("unexpected public or restricted-channel processing")
	}
	t.Setenv("PAKKA_MOD_ALL_CHANNELS", "true")
	if c := Load(); c.DiscordPublicSupport || !c.ModAllChannels {
		t.Fatal("moderation must not enable support")
	}
	t.Setenv("PAKKA_DISCORD_PUBLIC_SUPPORT", "true")
	if c := Load(); !c.DiscordPublicSupport || !c.ModAllChannels {
		t.Fatal("flags unavailable")
	}
}
