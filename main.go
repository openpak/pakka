// Command pakka runs the Pakka diagnostic harness: a server-side Go service
// exposing bounded read-only diagnostic checks and model-guided
// investigations over HTTP, plus a Discord bot entry point. See README.md
// and docs/architecture.md.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"pakka/internal/agy"
	"pakka/internal/chat"
	"pakka/internal/config"
	"pakka/internal/diagnostics"
	"pakka/internal/discord"
	"pakka/internal/memberroles"

	"pakka/internal/eshop"
	"pakka/internal/fairplay"
	"pakka/internal/helpforum"
	"pakka/internal/investigate"
	"pakka/internal/liveevents"
	"pakka/internal/moderation"
	"pakka/internal/news"
	"pakka/internal/officialevents"
	"pakka/internal/ops"
	"pakka/internal/publisher"
	"pakka/internal/releases"
	"pakka/internal/server"
	"pakka/internal/shopcore"
	"pakka/internal/splatfest"
	"pakka/internal/store"
	"pakka/internal/tickets"
)

func main() {
	if err := run(); err != nil {
		slog.Error("pakka failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	cfg := config.Load()
	if len(os.Args) > 1 && os.Args[1] == "rewards" {
		return rewardsCommand(context.Background(), cfg, os.Args[2:], os.Stdin, os.Stdout)
	}
	runner := diagnostics.NewRunner(cfg)
	investigator := investigate.NewInvestigator(cfg)
	var model investigate.Model
	health := ops.New(cfg.AgyMaxConcurrent, log)
	var monitorClient, decisionClient *agy.Client
	if cfg.AgyEnabled {
		if _, err := exec.LookPath(cfg.AgyBin); err != nil {
			log.Warn("agy CLI enabled but executable not found on PATH", "bin", cfg.AgyBin, "err", err)
		}
		baseClient := newAgyClient(cfg, health, cfg.AgyModel, cfg.AgyEffort)
		monitorClient = baseClient.WithModel(cfg.AgyMonitorModel, cfg.AgyMonitorEffort)
		decisionClient = baseClient.WithModel(cfg.AgyDecisionModel, cfg.AgyDecisionEffort)
		model = investigate.ClientModel{Client: decisionClient.For("Investigation", true)}
		log.Info("agy CLI integration enabled",
			"bin", cfg.AgyBin,
			"monitor_model", monitorClient.ModelName(),
			"decision_model", decisionClient.ModelName())
	} else {
		log.Info("agy CLI integration disabled (set PAKKA_AGY_ENABLED=true or a PAKKA_AGY_* model to enable)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := openState(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer st.Close()
	feed, err := discord.NewStaffFeed(st, cfg)
	if err != nil {
		return fmt.Errorf("load staff activity: %w", err)
	}

	var statusMonitor *discord.Monitor
	var bot *discord.Bot
	var shops map[string]*eshop.BrokenTracker
	var eshopWatcher *eshop.Watcher
	var lander *news.Lander
	var relay discord.Sender
	if cfg.DiscordToken != "" {
		b, err := discord.New(cfg, runner, investigator, model, log)
		if err != nil {
			return err
		}
		b.SetStaffFeed(feed)
		if cfg.DiscordGateway {
			if err := b.Start(); err != nil {
				return fmt.Errorf("discord: %w", err)
			}
			defer b.Stop()
			log.Info("discord connected")
			go b.RunStickyGuides(ctx, cfg.DiscordStickyChannels, cfg.StateDir)
			go memberroles.Run(ctx, b.Session(), cfg.DiscordStaffGuild, cfg.StateDir, cfg.TicketsWebsiteURL, os.Getenv("PAKKA_MEMBERSHIP_KEY"), os.Getenv("PAKKA_ROLE_LAYOUT"), log)
		} else {
			log.Info("discord gateway disabled: REST-only alerts mode")
		}
		bot = b
		go b.RunSuggestions(ctx)
		relay = b.NewsRedactingSender(cfg.EshopAnnounceChannel)
		statusMonitor = startMonitor(ctx, cfg, b, log)
		shops, eshopWatcher = startEshop(ctx, cfg, b, st, log)
		startShopAdmin(cfg, b, shops, eshopWatcher, log)
		lander = startLanding(cfg, b, log)
		startReleases(ctx, cfg, b, st, log)
		startCommunityReleases(ctx, cfg, b, st, log)
	} else {
		log.Info("discord disabled: no bot token configured")
	}
	var watcher *discord.LogWatcher
	if bot != nil && (cfg.LogModChannel != "" || cfg.LogOpsChannel != "") {
		watcher = discord.NewLogWatcher(cfg.LogWatchUnits,
			cfg.LogModChannel, cfg.LogOpsChannel,
			discord.SenderAnnouncer{Sender: bot.RedactingSender()}, 30*time.Minute, log)
		hosts := strings.Fields(os.Getenv("PAKKA_EXPECTED_HOSTS"))
		watcher.ExpectHosts(hosts)
		bot.SetAgentWatcher(watcher)
		log.Info("log watcher started")
	} else {
		log.Info("log watcher disabled: needs bot plus alert channels")
	}
	var sendOps func(string) error
	if bot != nil && cfg.LogOpsChannel != "" && cfg.LogOpsChannel != cfg.DiscordStatusChannel {
		ann := discord.SenderAnnouncer{Sender: bot.RedactingSender()}
		sendOps = func(text string) error { return ann.Announce(cfg.LogOpsChannel, text) }
	}
	go health.Run(ctx, sendOps)
	pub, writer := startPublisher(ctx, cfg, health, bot, decisionClient, st, log)
	sf := startSplatfest(ctx, cfg, bot, pub, st, log)
	le := startLiveEvents(ctx, cfg, bot, pub, st, log)
	oe := startOfficialEvents(ctx, cfg, pub, st, log)
	chatSvc := startChat(ctx, cfg, health, investigator, decisionClient, model, st, log, supportChecks(statusMonitor, eshopWatcher))
	modSvc := startModeration(ctx, cfg, bot, chatSvc, monitorClient, decisionClient, st, log)
	ticketBridge := startTickets(cfg, bot, log)
	var ticketResolver *tickets.Client
	if cfg.TicketsAutoResolve && cfg.TicketsWebsiteKey != "" && cfg.TicketsIngestKey != "" {
		ticketResolver = tickets.NewClient(cfg.TicketsWebsiteURL, cfg.TicketsWebsiteKey)
		ticketResolver.Check = supportChecks(statusMonitor, eshopWatcher)
		log.Info("automatic website and app ticket replies enabled")
	}
	helpForumSvc := startHelpForum(ctx, cfg, bot, log)
	triageDone := startTriage(ctx, cfg, bot, ticketBridge, helpForumSvc, runner, monitorClient, decisionClient, st, log)
	var fluxTrigger discord.T3Trigger
	if cfg.T3WebhookSecret != "" && cfg.T3WebhookURL != "" {
		fluxTrigger = discord.NewWebhookT3Trigger(cfg.T3WebhookURL, cfg.T3WebhookSecret)
	}
	discord.StartFluxerGames(ctx, st, pub, log)
	discord.StartFluxerBoards(ctx, tickets.NewClient(cfg.TicketsWebsiteURL, cfg.TicketsWebsiteKey), log)
	discord.StartFluxerTickets(ctx, st, fluxTrigger, log, tickets.NewClient(cfg.TicketsWebsiteURL, cfg.TicketsWebsiteKey), ticketBridge)
	fp, err := fairplay.New(st)
	if err != nil {
		return err
	}
	var fpHandler http.Handler
	if fp != nil {
		fpHandler = fp
		if chatSvc != nil {
			chatSvc.EraseFairPlay = fp.Erase
		}
	}
	var important, exceptional investigate.Model
	var channelModel investigate.Model
	if decisionClient != nil {
		channelModel = investigate.ClientModel{Client: decisionClient.For("Community reply draft", false)}
	}
	if decisionClient != nil && envTrue("PAKKA_ADAPTIVE") {
		important = investigate.ClientModel{Client: decisionClient.For("Important announcements", false)}
		exceptional = investigate.ClientModel{Client: decisionClient.WithModel("gemini-4-carbon-high", "high").For("Staff investigation", true)}
		log.Info("adaptive profiles enabled")
	}
	var modActor server.ModActor
	if bot != nil {
		modActor = bot
	}
	api := server.New(server.Options{
		FairPlay:         fpHandler,
		Metrics:          health,
		Important:        important,
		ChannelModel:     channelModel,
		Exceptional:      exceptional,
		Runner:           runner,
		Investigator:     investigator,
		Model:            model,
		LogWatcher:       watcher,
		Publisher:        pub,
		Splatfest:        sf,
		LiveEvents:       le,
		OfficialEvents:   oe,
		Writer:           writer,
		Chat:             chatSvc,
		Moderation:       modSvc,
		ModActor:         modActor,
		ModIngestKey:     cfg.ModIngestKey,
		Tickets:          ticketBridge,
		TicketResolver:   ticketResolver,
		StaffFeed:        feed,
		TicketsIngestKey: cfg.TicketsIngestKey,
		ReportSnapshot:   cfg.ReportSnapshot,
		Triage:           bot.Triage(),
		T3CallbackKey:    cfg.T3WebhookSecret,
		Shops:            shops,
		Lander:           lander,
		Relay:            relay,
		MaxRuns:          cfg.MaxRuns,
		Log:              log,
	})
	if dir := os.Getenv("PAKKA_COMMUNITY_CALENDAR_DIR"); dir != "" {
		go api.PublishCalendar(ctx, dir)
	} else {
		discord.StartFluxerCalendar(ctx, st, pub, log, api.FluxerCalendar)
	}
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("pakka listening", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		log.Info("pakka shutting down")
		err := srv.Shutdown(shutdown)
		if errors.Is(err, context.DeadlineExceeded) {
			_ = srv.Close()
			err = nil
		}
		if triageDone != nil {
			log.Info("draining in-flight triage evaluations")
			select {
			case <-triageDone:
			case <-shutdown.Done():
				log.Warn("triage shutdown deadline reached")
			}
		}
		return err
	case err := <-errCh:
		return err
	}
}

// startMonitor launches outage announcements when a status channel and at
// least one valid target are configured.
func startMonitor(ctx context.Context, cfg config.Config, b *discord.Bot, log *slog.Logger) *discord.Monitor {
	targets := discord.ParseTargets(cfg.StatusTargetsRaw)
	if cfg.DiscordStatusChannel == "" || len(targets) == 0 {
		log.Info("status monitor disabled: needs status channel and targets")
		return nil
	}
	mon := discord.NewMonitor(targets, cfg.StatusInterval,
		discord.NewNetProber(cfg.CheckTimeout),
		discord.SenderAnnouncer{Sender: b.RedactingSender()},
		cfg.DiscordStatusChannel, log)
	mon.SetDownAfter(cfg.StatusDownAfter)
	mon.SetDepends(discord.ParseDepends(cfg.StatusDependsRaw))
	if cfg.AlertsChannel != "" {
		mon.SetAlertsMirror(discord.SenderAnnouncer{Sender: b.RedactingSender()}, cfg.AlertsChannel)
	}
	b.SetAgentMonitor(mon)
	go mon.Run(ctx)
	log.Info("status monitor started", "targets", len(targets))
	return mon
}

// startEshop launches eShop update monitoring when the store API and both
// announce channels are configured. Run on one host only: every instance
// would otherwise post the same announcements. It returns the broken-build
// trackers (one per managed console) for the HTTP intake, or nil when the
// watcher is disabled.
func startEshop(ctx context.Context, cfg config.Config, b *discord.Bot, st *store.Store, log *slog.Logger) (map[string]*eshop.BrokenTracker, *eshop.Watcher) {
	if cfg.EshopAPIBase == "" || cfg.AlertsChannel == "" || cfg.EshopAnnounceChannel == "" {
		log.Info("eshop watcher disabled: needs api base plus staff and announce channels")
		return nil, nil
	}
	sources, err := eshop.ParseSources(cfg.EshopSources)
	if err != nil {
		log.Warn("eshop watcher: bad sources, catalog tracking only", "err", err)
		sources = map[string]string{}
	}
	var trigger eshop.Trigger
	if cfg.EshopSyncCommand != "" {
		trigger = eshop.NewCommandTrigger(cfg.EshopSyncCommand, cfg.EshopSyncTimeout, cfg.EshopSyncCooldown)
	} else {
		log.Info("eshop watcher: no sync command, detect and announce only")
	}
	// The catalog list is megabytes; give both clients room regardless of
	// the fast diagnostics timeout.
	timeout := max(cfg.CheckTimeout, 30*time.Second)
	w := eshop.New(
		eshop.NewStoreClient(cfg.EshopAPIBase, cfg.EshopInternalKey, timeout),
		eshop.NewGitHubClient(cfg.GitHubToken, timeout),
		trigger,
		discord.SenderAnnouncer{Sender: b.RedactingSender()},
		discord.SenderAnnouncer{Sender: b.NewsRedactingSender(cfg.EshopAnnounceChannel)},
		cfg.AlertsChannel, cfg.EshopAnnounceChannel,
		sources, log)
	b.SetEshopWatcher(w)
	staff := discord.SenderAnnouncer{Sender: b.RedactingSender()}
	var core *shopcore.Client
	if cfg.ShopCoreURL != "" {
		core = shopcore.New(cfg.ShopCoreURL, cfg.ShopCoreKey)
	} else {
		log.Info("shop-core not configured: the Switch broken tracker stays on the legacy state doc")
	}
	trackers := map[string]*eshop.BrokenTracker{}
	for _, console := range strings.Split(cfg.ShopConsoles, ",") {
		console = strings.ToLower(strings.TrimSpace(console))
		if console == "" || trackers[console] != nil {
			continue
		}
		label := eshop.ConsoleLabel(console, shopConsoleNames[console])
		switch {
		case core != nil:
			t := eshop.NewConsoleBrokenTracker(console, label, staff, cfg.AlertsChannel, cfg.EshopBrokenAfter,
				eshop.CoreBackend(core, console), log)
			if console == "switch" {
				t.MigrateLegacy(st.Doc("eshop-broken"))
			}
			trackers[console] = t
		case console == "switch":
			trackers[console] = eshop.NewBrokenTracker(staff, cfg.AlertsChannel, cfg.EshopBrokenAfter, st, log)
		default:
			log.Warn("shop broken watch: no shop-core, memory only", "console", console)
			trackers[console] = eshop.NewConsoleBrokenTracker(console, label, staff, cfg.AlertsChannel, cfg.EshopBrokenAfter, nil, log)
		}
	}
	if core != nil {
		w.SetPaused(func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cs, err := core.Consoles(ctx)
			if err != nil {
				return false
			}
			for _, c := range cs {
				if c.Console == "switch" {
					return c.Paused
				}
			}
			return false
		})
	}
	go w.Run(ctx, cfg.EshopInterval)
	go w.RunDigest(ctx, cfg.EshopDigestInterval)
	log.Info("eshop watcher started", "sources", len(sources), "shop_consoles", len(trackers))
	return trackers, w
}

// startShopAdmin turns on the `!pakka shop` commands. They need shop-core (catalog, runs, pause)
// but not the watcher, so the gateway instance (which has no eShop settings) gets them too.
func startShopAdmin(cfg config.Config, b *discord.Bot, trackers map[string]*eshop.BrokenTracker, w *eshop.Watcher, log *slog.Logger) {
	var core *shopcore.Client
	if cfg.ShopCoreURL != "" {
		core = shopcore.New(cfg.ShopCoreURL, cfg.ShopCoreKey)
	}
	var consoles []string
	for _, c := range strings.Split(cfg.ShopConsoles, ",") {
		if c = strings.ToLower(strings.TrimSpace(c)); c != "" {
			consoles = append(consoles, c)
		}
	}
	if core == nil && len(trackers) == 0 {
		return
	}
	b.SetShopAdmin(discord.ShopAdmin{Core: core, Watcher: w, Trackers: trackers, Consoles: consoles})
	log.Info("shop commands enabled", "consoles", consoles, "shop_core", core != nil)
}

// shopConsoleNames are display names for the consoles Pakka can manage.
var shopConsoleNames = map[string]string{"switch": "Switch", "wiiu": "Wii U"}

// newAgyClient constructs an agy CLI client sharing process-level binary,
// auth, workdir, and timeout settings with a specific model/effort profile.
func newAgyClient(cfg config.Config, health *ops.Monitor, model, effort string) *agy.Client {
	return agy.NewClient(agy.Options{
		Monitor:      health,
		Bin:          cfg.AgyBin,
		Model:        model,
		Effort:       effort,
		Provider:     cfg.AgyProvider,
		GeminiAPIKey: cfg.AgyGeminiAPIKey,
		WorkDir:      cfg.AgyWorkDir,
		Timeout:      cfg.AgyTimeout,
	})
}

// agyWriter lets the publisher use agy CLI for drafts. Its output is
// only ever queued for staff review.
type agyWriter struct{ c *agy.Client }

func (w agyWriter) Write(ctx context.Context, system, user string) (string, error) {
	reply, err := w.c.For("Highlights", false).Chat(ctx, []agy.Message{
		{Role: agy.RoleSystem, Content: system},
		{Role: agy.RoleUser, Content: user},
	}, nil)
	return reply.Content, err
}

// startPublisher builds the publisher when OpenVerse is configured: the
// official-account posts, the News mirror, the review queue and the staff
// commands. Run on one host only, like the eShop watcher.
func startPublisher(ctx context.Context, cfg config.Config, health *ops.Monitor, b *discord.Bot, dc *agy.Client, st *store.Store, log *slog.Logger) (*publisher.Service, publisher.Writer) {
	pcfg := publisher.LoadConfig(os.Getenv)
	if !pcfg.Enabled() {
		log.Info("publisher disabled: needs PAKKA_OPENVERSE_URL and PAKKA_OPENVERSE_KEY")
		return nil, nil
	}
	var ov publisher.OpenVerse = publisher.NewOpenVerse(pcfg.OpenVerseURL, pcfg.OpenVerseKey, 0)
	var news publisher.NewsAdmin
	if pcfg.NewsBase != "" {
		news = publisher.NewNews(pcfg.NewsBase, pcfg.NewsKey, 0)
	}
	pcfg.Store, pcfg.StateDir = st, ""
	svc, err := publisher.New(pcfg, ov, news, log)
	if err != nil {
		log.Error("publisher disabled: cannot start", "err", err)
		return nil, nil
	}
	if err := svc.ConfigureBulletins(os.Getenv); err != nil {
		log.Error("Community bulletin publishing disabled", "err", err)
	} else if svc.BulletinsEnabled() && os.Getenv("PAKKA_COMMUNITY_BULLETIN_TARGET") == "fluxer" {
		log.Info("Community bulletin destination ready", "target", "fluxer")
	}
	svc.OnMirrorFailure = health.MirrorFailure
	if !pcfg.Kill && pcfg.Categories[publisher.CatAnnounce] {
		extras := discord.RedactExtras(cfg)
		feed, err := svc.NewCatalogUpdates(os.Getenv, cfg.EshopAPIBase, func(text string) string { return discord.RedactWith(text, extras) })
		if err != nil {
			log.Error("Community eShop updates disabled", "err", err)
		} else if feed != nil {
			catalog := eshop.NewStoreClient(cfg.EshopAPIBase, cfg.EshopInternalKey, max(cfg.CheckTimeout, 30*time.Second))
			go feed.Run(ctx, catalog, cfg.EshopInterval)
		}
	}
	if b != nil && cfg.EshopAnnounceChannel != "" && !pcfg.Kill && pcfg.Categories[publisher.CatAnnounce] {
		fluxer, err := svc.NewFluxer(os.Getenv, cfg.EshopAnnounceChannel)
		if err != nil {
			log.Error("Fluxer updates disabled", "err", err)
		}
		if dir := os.Getenv("PAKKA_COMMUNITY_FEED_DIR"); dir != "" || fluxer != nil {
			go b.RunCommunityFeed(ctx, dir, cfg.EshopAnnounceChannel, fluxer, log)
		}
	}
	if b != nil && cfg.AlertsChannel != "" {
		ann := discord.SenderAnnouncer{Sender: b.RedactingSender()}
		svc.Notify = func(msg string) {
			if err := ann.Announce(cfg.AlertsChannel, msg); err != nil {
				log.Warn("publisher staff notice failed", "err", err)
			}
		}
	}
	if b != nil {
		b.SetPublisher(svc)
	}
	// The highlights writer: the decision model, or its own agy profile when
	// PAKKA_PUBLISH_AGY_ENABLED / PAKKA_PUBLISH_AGY_MODEL is set (so the
	// publisher can use a model without switching Discord features on).
	var w publisher.Writer
	if dc != nil {
		if envTrue("PAKKA_ADAPTIVE") {
			dc = dc.WithModel("gemini-4-hydrogen-low", "low")
		}
		w = agyWriter{dc}
	}
	pubModel := strings.TrimSpace(os.Getenv("PAKKA_PUBLISH_AGY_MODEL"))
	pubEffort := strings.TrimSpace(os.Getenv("PAKKA_PUBLISH_AGY_EFFORT"))
	if pubModel != "" || pubEffort != "" || envTrue("PAKKA_PUBLISH_AGY_ENABLED") {
		if pubModel == "" {
			pubModel = cfg.AgyDecisionModel
		}
		if pubEffort == "" {
			pubEffort = cfg.AgyDecisionEffort
		}
		w = agyWriter{newAgyClient(cfg, health, pubModel, pubEffort)}
	}
	if news != nil {
		go svc.RunMirror(ctx, pcfg.MirrorInterval)
	}
	go svc.RunHighlights(ctx, w, pcfg.HighlightsEvery)
	cats := make([]string, 0, len(pcfg.Categories))
	for c := range pcfg.Categories {
		cats = append(cats, c)
	}
	log.Info("publisher started", "killed", svc.Killed(), "categories", cats, "news", news != nil, "admin_api", pcfg.AdminKey != "")
	return svc, w
}

// startChat starts the player chat service when PAKKA_CHAT_KEY is set. It
// shares this one Pakka process; there is no second service.
//
// The chat model is the process decision model unless PAKKA_CHAT_AGY_ENABLED
// or PAKKA_CHAT_AGY_MODEL is set, which gives chat its own agy profile so
// enabling chat does not switch Discord and publisher features on.
func startChat(ctx context.Context, cfg config.Config, health *ops.Monitor, inv *investigate.Investigator, dc *agy.Client, model investigate.Model, st *store.Store, log *slog.Logger, check func(string, string, string) string) *chat.Service {
	ccfg := chat.LoadConfig("")
	ccfg.Store = st
	if ccfg.Key == "" {
		log.Info("player chat disabled: no PAKKA_CHAT_KEY")
		return nil
	}
	chatModel := strings.TrimSpace(os.Getenv("PAKKA_CHAT_AGY_MODEL"))
	chatEffort := strings.TrimSpace(os.Getenv("PAKKA_CHAT_AGY_EFFORT"))
	if chatModel != "" || chatEffort != "" || envTrue("PAKKA_CHAT_AGY_ENABLED") {
		if chatModel == "" {
			chatModel = cfg.AgyDecisionModel
		}
		if chatEffort == "" {
			chatEffort = cfg.AgyDecisionEffort
		}
		c := newAgyClient(cfg, health, chatModel, chatEffort)
		model = investigate.ClientModel{Client: c.For("Chat", false)}
		log.Info("player chat uses its own agy model", "model", c.ModelName())
	} else if dc != nil && model == nil {
		model = investigate.ClientModel{Client: dc}
	}
	diagnosticModel := model
	if dc != nil && chatModel == "" && chatEffort == "" && !envTrue("PAKKA_CHAT_AGY_ENABLED") {
		model = investigate.ClientModel{Client: dc.For("Chat", false)}
	}
	agent := &chat.Agent{
		Model:   model,
		Docs:    chat.NewDocs(ccfg.DocsIndexURL, ccfg.DocsBaseURL),
		Website: chat.NewWebsite(ccfg.WebsiteURL, ccfg.Key),
	}
	if dc != nil && envTrue("PAKKA_ADAPTIVE") && chatModel == "" && chatEffort == "" && !envTrue("PAKKA_CHAT_AGY_ENABLED") {
		agent.Metrics = health
		agent.Fast = investigate.ClientModel{Client: dc.WithModel("gemini-4-hydrogen-low", "low").For("Chat", false)}
		cache := &tickets.Client{Check: check}
		agent.Verified = func(text string) string { answer, _ := cache.Suggest("Help", "other", text); return answer }
	}
	if model != nil {
		agent.Diagnose = func(ctx context.Context, symptoms string) (string, error) {
			f, results, err := inv.Run(ctx, diagnosticModel, chat.Sanitize(symptoms))
			if err != nil {
				return "", err
			}
			type row struct{ Check, Outcome, Summary string }
			rows := []row{}
			for _, r := range results {
				rows = append(rows, row{r.CheckID, string(r.Outcome), r.Summary})
			}
			b, _ := json.Marshal(map[string]any{"finding": f, "checks": rows})
			return string(b), nil
		}
	}
	svc, err := chat.New(ccfg, agent, log)
	if err != nil {
		log.Error("player chat disabled", "err", err)
		return nil
	}
	go svc.Run(ctx)
	log.Info("player chat enabled", "model_configured", model != nil)
	return svc
}

// startModeration launches the multi-model conversation moderation monitor:
// the lightweight monitorClient screens messages across Discord, player chat,
// and POST /v1/moderation/messages, and when a stronger decisionClient is
// configured it confirms flagged items before posting a Discord review card
// with human-moderator action buttons (dismiss, silence, kick, ban).
func startModeration(ctx context.Context, cfg config.Config, b *discord.Bot, chatSvc *chat.Service, monitorClient, decisionClient *agy.Client, st *store.Store, log *slog.Logger) *moderation.Service {
	if !cfg.ModMonitorEnabled || monitorClient == nil {
		log.Info("chat moderation monitor disabled: needs agy CLI and PAKKA_MOD_MONITOR (plus review channel)")
		return nil
	}
	var decider moderation.Decider
	if decisionClient != nil && !decisionClient.EqualProfile(monitorClient) {
		decider = moderation.AgyDecider{Client: decisionClient.For("Moderation review", true)}
	}
	redactExtras := discord.RedactExtras(cfg)
	var policy *moderation.Policy
	if raw := os.Getenv("PAKKA_MOD_START"); raw != "" && cfg.DiscordGateway {
		start, err := time.Parse(time.RFC3339, raw)
		guild := os.Getenv("PAKKA_MOD_GUILD")
		if err != nil || guild == "" || b == nil || !st.Durable() || cfg.ModReviewChannel == "" || decider == nil {
			log.Error("chat policy disabled: check start, guild, storage, review channel and decision model")
		} else {
			policy = b.WarningPolicy(st, start, guild, os.Getenv("PAKKA_MOD_LANGUAGES"))
			log.Info("Discord warning policy configured", "effective", start.UTC())
		}
	}
	svc := moderation.New(moderation.Options{
		Policy:               policy,
		Screener:             moderation.AgyScreener{Client: monitorClient.For("Moderation screening", true)},
		Decider:              decider,
		Store:                st,
		Redact:               func(s string) string { return discord.RedactWith(s, redactExtras) },
		Cooldown:             cfg.ModCooldown,
		MinSeverity:          moderation.Severity(cfg.ModMinSeverity),
		SelfHarmContextDelay: 10 * time.Second,
		Log:                  log,
	})
	if b != nil {
		b.SetModeration(svc, cfg.ModReviewChannel, cfg.ModChannels)
	}
	if chatSvc != nil {
		chatSvc.ForgetModeration = svc.ForgetPlayer
		chatSvc.SetModerationHook(func(accountID, convID, text string) {
			svc.Submit(moderation.Message{
				Source:   "player-chat",
				RoomID:   convID,
				AuthorID: accountID,
				Content:  text,
			})
		})
	}
	go svc.Run(ctx)
	log.Info("chat moderation monitor started",
		"all_channels", cfg.ModAllChannels && cfg.DiscordStaffGuild != "" && len(cfg.ModChannels) == 0,
		"models", svc.String(),
		"review_channel", cfg.ModReviewChannel,
		"min_severity", cfg.ModMinSeverity)
	return svc
}

// startTickets enables the unified Discord + website support ticket bridge
// when PAKKA_DISCORD_TICKETS_FORUM and website's internal key are set.
func startTickets(cfg config.Config, b *discord.Bot, log *slog.Logger) *discord.TicketBridge {
	if b == nil || cfg.DiscordTicketsForum == "" || cfg.TicketsWebsiteKey == "" {
		log.Info("tickets bridge disabled: needs discord bot, PAKKA_DISCORD_TICKETS_FORUM, and website internal key")
		return nil
	}
	tb := discord.NewTicketBridge(discord.TicketBridgeOptions{
		Store:        tickets.NewClient(cfg.TicketsWebsiteURL, cfg.TicketsWebsiteKey),
		Discord:      b.NewTicketDiscord(),
		ForumChannel: cfg.DiscordTicketsForum,
		PanelChannel: cfg.DiscordTicketPanelChannel,
		PublicURL:    cfg.TicketsPublicURL,
		Log:          log,
	})
	b.SetTickets(tb)
	log.Info("tickets bridge started",
		"forum_channel", cfg.DiscordTicketsForum,
		"panel_channel", cfg.DiscordTicketPanelChannel,
		"website", cfg.TicketsWebsiteURL)
	return tb
}

// startHelpForum builds the Community Help forum manager & Video Guides catalog.
// Even when PAKKA_COMMUNITY_URL is unset, the embedded 11-language catalog still
// powers zero-token Discord redirects to Video Guides and Help forum channels.
// When PAKKA_COMMUNITY_URL and PAKKA_COMMUNITY_PUBLISH_KEY are configured (and
// PAKKA_HELP_FORUM_SYNC is true), Pakka also idempotently syncs all catalog
// entries into openpak-chat across every active Help forum language channel and
// publishes newly reported problems.
func startHelpForum(ctx context.Context, cfg config.Config, b *discord.Bot, log *slog.Logger) *helpforum.Service {
	var backend helpforum.Backend
	if cfg.HelpForumSyncEnabled && cfg.CommunityURL != "" && cfg.CommunityPublishKey != "" {
		backend = helpforum.NewHTTPClient(cfg.CommunityURL, cfg.CommunityPublishKey)
	}
	redactExtras := discord.RedactExtras(cfg)
	svc, err := helpforum.New(helpforum.Options{
		Backend:      backend,
		MediaBaseURL: cfg.GuidesMediaBaseURL,
		AutoAdd:      cfg.HelpForumAutoAdd,
		Redactor:     func(s string) string { return discord.RedactWith(s, redactExtras) },
		Log:          log,
	})
	if err != nil {
		log.Error("help forum manager failed to initialize", "err", err)
		return nil
	}
	if b != nil {
		b.SetHelpForum(svc)
	}
	if backend != nil {
		go svc.Run(ctx, cfg.HelpForumSyncInterval)
		log.Info("community help forum sync started",
			"catalog_entries", len(svc.Catalog()),
			"auto_add", cfg.HelpForumAutoAdd,
			"interval", cfg.HelpForumSyncInterval.String())
	} else {
		log.Info("community help forum running in catalog-only mode (set PAKKA_COMMUNITY_URL and PAKKA_COMMUNITY_PUBLISH_KEY to sync posts)",
			"catalog_entries", len(svc.Catalog()))
	}
	return svc
}

// startTriage monitors #help, #bug-reports, and newly opened support tickets
// using the Neon decision/triage model, validating each post against docs and
// live service status and offering one-click T3 Code threads for verified bugs.
func startTriage(ctx context.Context, cfg config.Config, b *discord.Bot, tb *discord.TicketBridge, hf *helpforum.Service, runner *diagnostics.Runner, monitorClient, decisionClient *agy.Client, st *store.Store, log *slog.Logger) <-chan struct{} {
	if b == nil || !cfg.DiscordGateway || !cfg.DiscordTriageEnabled || decisionClient == nil {
		log.Info("support triage monitor disabled: needs discord gateway, agy CLI, PAKKA_DISCORD_TRIAGE, and help/bug channels")
		return nil
	}
	if cfg.SupportSetupChannel == "" && len(cfg.SupportHelpChannels) == 0 && cfg.SupportBugChannel == "" && tb == nil {
		log.Info("support triage monitor disabled: no help, bug-reports, or tickets configured")
		return nil
	}
	triageClient := decisionClient.WithModel(cfg.AgyTriageModel, cfg.AgyTriageEffort)
	var fastModel investigate.Model
	if monitorClient != nil {
		fastModel = investigate.ClientModel{Client: monitorClient.For("Translation", false)}
	}
	ccfg := chat.LoadConfig("")
	t3Trigger := discord.NewWebhookT3Trigger(cfg.T3WebhookURL, cfg.T3WebhookSecret).WithFollowupURL(cfg.T3FollowupWebhookURL)
	var ticketFast, ticketHigh investigate.Model
	if envTrue("PAKKA_ADAPTIVE") {
		ticketFast = investigate.ClientModel{Client: triageClient.WithModel("gemini-4-hydrogen-low", "low").For("Ticket classification", false)}
		ticketHigh = investigate.ClientModel{Client: triageClient.WithModel("gemini-4-neon-high", "high").For("Complex ticket", true)}
	}
	tm := discord.NewTriageMonitor(discord.TriageOptions{TicketFast: ticketFast, TicketHigh: ticketHigh,
		Model:          investigate.ClientModel{Client: triageClient.For("Support triage", true)},
		FastModel:      fastModel,
		ModelLabel:     triageClient.ModelName(),
		HelpChannel:    cfg.SupportSetupChannel,
		HelpChannels:   cfg.SupportHelpChannels,
		BugChannel:     cfg.SupportBugChannel,
		AlertsChannel:  cfg.AlertsChannel,
		TicketsEnabled: tb != nil,
		Docs:           chat.NewDocs(ccfg.DocsIndexURL, ccfg.DocsBaseURL),
		HelpForum:      hf,
		Monitor:        b.AgentMonitor(),
		Watcher:        b.AgentWatcher(),
		Runner:         runner,
		Replier:        b.TriageReplier(),
		T3:             t3Trigger,
		Store:          st,
		Cooldown:       cfg.TriageCooldown,
		Log:            log,
	})
	if tm == nil {
		return nil
	}
	b.SetTriage(tm)
	go b.RunHelpStatuses(ctx)
	if tb != nil {
		tb.SetTriage(tm)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tm.Run(ctx)
	}()
	log.Info("support triage monitor started",
		"public_support", cfg.DiscordPublicSupport && cfg.DiscordStaffGuild != "",
		"model", triageClient.ModelName(),
		"help_channels", tm.HelpChannelIDs(),
		"bug_channel", cfg.SupportBugChannel,
		"alerts_channel", cfg.AlertsChannel,
		"tickets", tb != nil,
		"t3_webhook", t3Trigger != nil,
		"cooldown", cfg.TriageCooldown.String())
	return done
}

func envTrue(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// startLanding builds the game-landing flow when the news admin API and
// both announce channels are configured. The staff channel is required:
// landing failures must page somewhere.
func startLanding(cfg config.Config, b *discord.Bot, log *slog.Logger) *news.Lander {
	if cfg.NewsAdminKey == "" || cfg.EshopAnnounceChannel == "" || cfg.AlertsChannel == "" {
		log.Info("game landing disabled: needs news admin key plus public and staff channels")
		return nil
	}
	client := news.NewClient(cfg.NewsAdminBase, cfg.NewsAdminKey, 0)
	log.Info("game landing enabled")
	lander := news.NewLander(client,
		discord.SenderAnnouncer{Sender: b.RedactingSender()},
		discord.SenderAnnouncer{Sender: b.NewsRedactingSender(cfg.EshopAnnounceChannel)},
		cfg.AlertsChannel, cfg.EshopAnnounceChannel, log)
	allowedHosts := publisher.LoadConfig(os.Getenv).ImageHosts
	if len(allowedHosts) == 0 {
		allowedHosts = []string{"openpak.org"}
	}
	lander.FetchImage = func(ctx context.Context, rawURL string) ([]byte, error) {
		b64, err := publisher.FetchImage(ctx, rawURL, allowedHosts)
		if err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(b64)
	}
	return lander
}

// startCommunityReleases launches the public release announcer for
// community-built emulators and apps (GitHub + Codeberg). Run on one host
// only so announcements are not duplicated.
func startCommunityReleases(ctx context.Context, cfg config.Config, b *discord.Bot, st *store.Store, log *slog.Logger) {
	apps := releases.ParseCommunityApps(cfg.CommunityReleases)
	if len(apps) == 0 || cfg.EshopAnnounceChannel == "" {
		log.Info("community release watch disabled: needs watched apps and an announce channel")
		return
	}
	timeout := max(cfg.CheckTimeout, 30*time.Second)
	w := releases.NewCommunityWatcher(
		releases.NewForgeClient(cfg.GitHubToken, timeout),
		apps,
		discord.SenderAnnouncer{Sender: b.NewsRedactingSender(cfg.EshopAnnounceChannel)},
		cfg.EshopAnnounceChannel, st, log)
	go w.Run(ctx, cfg.CommunityReleasesInterval)
	log.Info("community release watch started", "apps", len(apps), "interval", cfg.CommunityReleasesInterval.String())
}

// startReleases launches the stale-release nudge when watched repos are
// set. Run on one host only: every instance would post the same nudges.
func startReleases(ctx context.Context, cfg config.Config, b *discord.Bot, st *store.Store, log *slog.Logger) {
	repos := releases.ParseRepos(cfg.ReleaseWatch)
	if len(repos) == 0 || cfg.AlertsChannel == "" {
		log.Info("release watch disabled: needs watched repos and a staff channel")
		return
	}
	timeout := max(cfg.CheckTimeout, 30*time.Second)
	w := releases.NewWatcher(
		eshop.NewGitHubClient(cfg.GitHubToken, timeout),
		repos, cfg.ReleaseStaleAfter,
		discord.SenderAnnouncer{Sender: b.RedactingSender()},
		cfg.AlertsChannel, st, log)
	go w.Run(ctx, time.Hour)
	log.Info("release watch started", "repos", len(repos))
}

// openState opens Pakka's durable store. Postgres (PAKKA_DATABASE_URL) is the
// only production store: existing JSON files in PAKKA_STATE_DIR are copied in
// (never moved or deleted) and the files are not used afterwards. Without a
// DSN the process refuses to start when any feature that keeps state is
// enabled, unless PAKKA_ALLOW_FILE_STORE=1 asks for the local JSON files. An
// instance with no stateful feature (the diagnostics-only status box) needs
// no database and runs without one.
func openState(ctx context.Context, cfg config.Config, log *slog.Logger) (*store.Store, error) {
	if dsn := os.Getenv("PAKKA_DATABASE_URL"); dsn != "" {
		st, err := store.Open(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("state database: %w", err)
		}
		n, err := st.ImportFiles(ctx, cfg.StateDir, log)
		if err != nil {
			st.Close()
			return nil, fmt.Errorf("state import: %w", err)
		}
		log.Info("state store: postgres", "imported_docs", n.Docs, "imported_conversations", n.Conversations, "imported_audit", n.Audit)
		return st, nil
	}
	if os.Getenv("PAKKA_ALLOW_FILE_STORE") == "1" {
		if cfg.StateDir == "" {
			log.Warn("state store: memory only (PAKKA_ALLOW_FILE_STORE=1 without PAKKA_STATE_DIR)")
			return nil, nil
		}
		st, err := store.OpenFiles(cfg.StateDir)
		if err != nil {
			return nil, err
		}
		log.Warn("state store: local JSON files (PAKKA_ALLOW_FILE_STORE=1), not for production", "dir", cfg.StateDir)
		return st, nil
	}
	if f := statefulFeatures(cfg); len(f) > 0 {
		return nil, fmt.Errorf("PAKKA_DATABASE_URL is required: %s keep state (set PAKKA_ALLOW_FILE_STORE=1 for local development)", strings.Join(f, ", "))
	}
	log.Info("state store: none needed (no stateful feature enabled)")
	return nil, nil
}

// statefulFeatures names the enabled features that keep durable state.
func statefulFeatures(cfg config.Config) []string {
	var f []string
	discordOn := cfg.DiscordToken != ""
	if discordOn && cfg.EshopAPIBase != "" && cfg.AlertsChannel != "" && cfg.EshopAnnounceChannel != "" {
		f = append(f, "eshop broken watch")
	}
	if discordOn && len(releases.ParseRepos(cfg.ReleaseWatch)) > 0 && cfg.AlertsChannel != "" {
		f = append(f, "release watch")
	}
	if discordOn && cfg.EshopAnnounceChannel != "" && len(releases.ParseCommunityApps(cfg.CommunityReleases)) > 0 {
		f = append(f, "community releases")
	}
	if publisher.LoadConfig(os.Getenv).Enabled() {
		f = append(f, "publisher")
	}
	if cfg.SplatfestEnabled {
		f = append(f, "splatfest watch")
	}
	if cfg.EventsEnabled {
		f = append(f, "live-events watch")
	}
	if strings.TrimSpace(os.Getenv("PAKKA_CHAT_KEY")) != "" {
		f = append(f, "player chat")
	}
	return f
}

func startSplatfest(ctx context.Context, cfg config.Config, b *discord.Bot, pub *publisher.Service, st *store.Store, log *slog.Logger) *splatfest.Service {
	if !cfg.SplatfestEnabled {
		log.Info("splatfest watcher disabled")
		return nil
	}
	var announce func(channel, msg string) error
	if b != nil {
		annPub := discord.SenderAnnouncer{Sender: b.NewsRedactingSender(cfg.EshopAnnounceChannel)}
		annStaff := discord.SenderAnnouncer{Sender: b.RedactingSender()}
		announce = func(ch, msg string) error {
			if ch == cfg.EshopAnnounceChannel {
				return annPub.Announce(ch, msg)
			}
			return annStaff.Announce(ch, msg)
		}
	}
	sf, err := splatfest.New(splatfest.Options{
		S1:              splatfest.NewS1Client(cfg.SplatfestS1URL, cfg.SplatfestS1JuddURL, cfg.SplatfestS1PublishURL, cfg.SplatfestS1PublishKey).WithJuddKey(cfg.SplatfestS1JuddKey),
		S2:              splatfest.NewS2Client(cfg.SplatfestS2URL).WithPublish(cfg.SplatfestS2PublishURL, cfg.SplatfestS2PublishKey).WithInternalKey(cfg.SplatfestS2InternalKey),
		S3:              splatfest.NewS3Client(cfg.SplatfestS3URL, cfg.SplatfestS3AdminKey),
		Rewards:         splatfest.NewRewardsClient(cfg.RewardsURL, cfg.RewardsAdminKey),
		Publisher:       pub,
		Store:           st,
		Announce:        announce,
		AnnounceChannel: cfg.EshopAnnounceChannel,
		AlertsChannel:   cfg.AlertsChannel,
		Communities: map[string]string{
			"s1": cfg.SplatfestCommunityS1,
			"s2": cfg.SplatfestCommunityS2,
			"s3": cfg.SplatfestCommunityS3,
		},
		Log: log,
	})
	if err != nil {
		log.Error("splatfest watcher disabled", "err", err)
		return nil
	}
	if pub != nil {
		pub.SetSplatfest(sf)
	}
	if b != nil {
		b.SetSplatfest(sf)
	}
	if sf.Enabled() {
		go sf.Run(ctx, cfg.SplatfestInterval)
	}
	log.Info("splatfest watcher started",
		"s1", cfg.SplatfestS1URL != "" || cfg.SplatfestS1JuddURL != "",
		"s1_publish", cfg.SplatfestS1PublishURL != "" && cfg.SplatfestS1PublishKey != "",
		"s2", cfg.SplatfestS2URL != "" || cfg.SplatfestS2PublishURL != "",
		"s2_publish", cfg.SplatfestS2PublishURL != "" && cfg.SplatfestS2PublishKey != "",
		"s3", cfg.SplatfestS3URL != "",
		"s3_publish", cfg.SplatfestS3URL != "" && cfg.SplatfestS3AdminKey != "",
		"rewards", cfg.RewardsURL != "" && cfg.RewardsAdminKey != "",
		"interval", cfg.SplatfestInterval.String())
	return sf
}

func startLiveEvents(ctx context.Context, cfg config.Config, b *discord.Bot, pub *publisher.Service, st *store.Store, log *slog.Logger) *liveevents.Service {
	if !cfg.EventsEnabled {
		log.Info("live-events watcher disabled")
		return nil
	}
	le, err := liveevents.New(liveevents.Options{
		S3:        liveevents.NewS3Client(cfg.SplatfestS3URL, cfg.SplatfestS3AdminKey),
		MK8:       liveevents.NewMKClient(liveevents.KindMK8Cup, cfg.MK8URL, cfg.MK8AdminKey),
		MK8D:      liveevents.NewMKClient(liveevents.KindMK8DCup, cfg.MK8DURL, cfg.MK8DAdminKey),
		Arms:      liveevents.NewArmsClient(cfg.ArmsURL, cfg.ArmsAdminKey),
		BCAT:      liveevents.NewBCATClient(cfg.BCATURL, cfg.BCATAdminKey),
		T99:       liveevents.NewT99Client(cfg.T99URL, cfg.T99InternalKey),
		Rewards:   splatfest.NewRewardsClient(cfg.RewardsURL, cfg.RewardsAdminKey),
		Publisher: pub,
		Store:     st,
		Log:       log,
	})
	if err != nil {
		log.Error("live-events watcher disabled", "err", err)
		return nil
	}
	if pub != nil {
		pub.SetLiveEvents(le)
	}
	if b != nil {
		b.SetLiveEvents(le)
	}
	if le.Enabled() {
		go le.Run(ctx, cfg.EventsInterval)
	}
	log.Info("live-events watcher started",
		"s3", cfg.SplatfestS3URL != "",
		"mk8", cfg.MK8URL != "",
		"mk8d", cfg.MK8DURL != "",
		"arms", cfg.ArmsURL != "",
		"bcat", cfg.BCATURL != "",
		"t99", cfg.T99URL != "",
		"rewards", cfg.RewardsURL != "" && cfg.RewardsAdminKey != "",
		"interval", cfg.EventsInterval.String())
	return le
}

func startOfficialEvents(ctx context.Context, cfg config.Config, pub *publisher.Service, st *store.Store, log *slog.Logger) *officialevents.Service {
	acnh := officialevents.NewACNHAdapter(cfg.NXBaasURL, cfg.NXBaasInternalKey)
	if !acnh.Configured() {
		log.Info("official-events orchestrator disabled: needs PAKKA_NXBAAS_URL/PAKKA_ESHOP_API_BASE and internal key")
		return nil
	}
	svc, err := officialevents.New(officialevents.Options{
		Adapters:  []officialevents.GiftDropAdapter{acnh},
		Publisher: pub,
		Store:     st,
		Log:       log,
	})
	if err != nil {
		log.Error("official-events orchestrator disabled", "err", err)
		return nil
	}
	if pub != nil {
		pub.SetOfficialEvents(svc)
	}
	if svc.Enabled() {
		go svc.Run(ctx, cfg.OfficialEventsInterval)
	}
	log.Info("official-events orchestrator started",
		"acnh", acnh.Configured(),
		"interval", cfg.OfficialEventsInterval.String())
	return svc
}
