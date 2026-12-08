// Command controlplane is the Go Control Plane: HTTP API, bot manager, queue
// and outbound sender. It replaces apps/control_plane in the strangler
// migration while keeping the same HTTP contract for the existing frontend.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"botcontrolplane/internal/ai"
	"botcontrolplane/internal/aiworker"
	"botcontrolplane/internal/api"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/boot"
	"botcontrolplane/internal/botmanager"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/defense"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/messaging"
	"botcontrolplane/internal/outbox"
	"botcontrolplane/internal/providers"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/scheduler"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/sender"
	"botcontrolplane/internal/store"
	"botcontrolplane/internal/timers"
	"botcontrolplane/internal/webhooks"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "controlplane: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	settings := config.Load()
	if err := boot.EnsureDirs(settings); err != nil {
		return fmt.Errorf("create data directories: %w", err)
	}
	logger, closeLog, err := buildLogger(settings)
	if err != nil {
		return err
	}
	defer closeLog()

	db, err := store.Open(settings.DatabasePath())
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	// Token prices are admin-editable and live in SQLite so every billing path
	// (reply, suggestion, vision, plugin surcharge) uses the same snapshot.
	tokenPrices, err := db.TokenPrices()
	if err != nil {
		return fmt.Errorf("load token prices: %w", err)
	}
	replyBase := features.DefaultReplyBaseTokenCost
	if price, ok := tokenPrices["reply_base"]; ok {
		replyBase = price
	}
	pluginPrices := make(map[string]float64, len(tokenPrices))
	for code, price := range tokenPrices {
		if code != "reply_base" {
			pluginPrices[code] = price
		}
	}
	features.SetTokenPrices(replyBase, pluginPrices)
	logger.Info("token prices loaded", "reply_base", features.ReplyBaseCost(),
		"overrides", len(pluginPrices))

	if err := boot.BootstrapBots(settings, db); err != nil {
		return fmt.Errorf("bootstrap bots: %w", err)
	}
	if err := boot.EnsureBotPaths(settings, db, logger); err != nil {
		return fmt.Errorf("repair bot paths: %w", err)
	}
	if err := boot.BootstrapAccounts(settings, db, logger); err != nil {
		return fmt.Errorf("bootstrap accounts: %w", err)
	}
	recovery, err := boot.RecoverAfterRestart(settings, db)
	if err != nil {
		return fmt.Errorf("restart recovery: %w", err)
	}
	if removed, pruneErr := boot.PruneEvents(db, settings.EventRetentionDays); pruneErr != nil {
		logger.Warn("event retention failed", "error", pruneErr)
	} else if removed > 0 {
		logger.Info("pruned old events", "rows", removed, "days", settings.EventRetentionDays)
	}
	if removed, pruneErr := db.PruneExpiredAuthSessions(store.Now()); pruneErr != nil {
		logger.Warn("session retention failed", "error", pruneErr)
	} else if removed > 0 {
		logger.Info("pruned expired sessions", "rows", removed)
	}

	hub := realtime.NewHub(func(botID string) string {
		row, err := db.QueryOne("SELECT owner_id FROM bots WHERE id = ?", botID)
		if err != nil || row == nil {
			return ""
		}
		return asString(row["owner_id"])
	})
	if err := hub.EnableJournal(db); err != nil {
		return fmt.Errorf("realtime journal: %w", err)
	}
	if removed, pruneErr := db.PruneRealtimeEvents(time.Now().Add(-24*time.Hour).UnixMilli(), 1_000_000); pruneErr != nil {
		logger.Warn("realtime retention failed", "error", pruneErr)
	} else if removed > 0 {
		logger.Info("pruned realtime events", "rows", removed)
	}
	go func() {
		// Child accounts lapse after 30 days; flip them to 'expired' hourly so
		// the UI and the session guard agree even without a login attempt.
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if affected, err := db.ExpireSubAccounts(store.Now()); err != nil {
				logger.Warn("sub account expiry failed", "error", err)
			} else if affected > 0 {
				logger.Info("expired sub accounts", "rows", affected)
			}
		}
	}()
	go func() {
		// The boot prune only runs once; a long-lived server needs a daily sweep
		// so audit/event churn cannot grow the table forever.
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if removed, err := boot.PruneEvents(db, settings.EventRetentionDays); err != nil {
				logger.Warn("event retention failed", "error", err)
			} else if removed > 0 {
				logger.Info("pruned old events", "rows", removed, "days", settings.EventRetentionDays)
			}
			if removed, err := db.PruneExpiredAuthSessions(store.Now()); err != nil {
				logger.Warn("session retention failed", "error", err)
			} else if removed > 0 {
				logger.Info("pruned expired sessions", "rows", removed)
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if removed, err := db.PruneRealtimeEvents(time.Now().Add(-24*time.Hour).UnixMilli(), 1_000_000); err != nil {
				logger.Warn("realtime retention failed", "error", err)
			} else if removed > 0 {
				logger.Info("pruned realtime events", "rows", removed)
			}
		}
	}()
	jobs := queue.New(func(name string, depth, threshold int) {
		severity := "warning"
		if depth >= settings.QueueCriticalDepth {
			severity = "critical"
		}
		logger.Warn("queue depth high", "queue", name, "depth", depth,
			"threshold", threshold, "severity", severity)
		hub.Publish("queue.depth_changed", nil, severity, map[string]any{
			"queue": name, "depth": depth, "threshold": threshold, "severity": severity,
		})
	})

	if len(recovery.FailedMessages) > 0 || len(recovery.AffectedBots) > 0 {
		hub.Publish("system.recovered", nil, "info", map[string]any{
			"affected_bots":   recovery.AffectedBots,
			"failed_messages": recovery.FailedMessages,
			"desired_running": recovery.DesiredRunning,
		})
	}

	manager := botmanager.New(settings, db, logger)
	manager.OnActivity = func(botID, status, reason string) {
		hub.Publish("bot.activity_changed", &botID, "info", map[string]any{
			"activity_status": status, "reason": reason,
		})
	}
	manager.OnLogin = func(botID, status, reason string) {
		// bot.login_changed is the contract the frontend has always listened for
		// (the Python control plane published it); keep the old name too.
		hub.Publish("bot.login_changed", &botID, "info", map[string]any{
			"login_status": status, "status": status, "reason": reason,
		})
		hub.Publish("bot.login_status_changed", &botID, "info", map[string]any{
			"login_status": status, "reason": reason,
		})
	}
	manager.OnStartup = func(botID string, progress int, stage *string) {
		payload := map[string]any{
			"progress": progress, "stage": stage,
			"startup_progress": progress, "startup_stage": stage,
		}
		hub.Publish("bot.startup_progress", &botID, "info", payload)
	}
	manager.OnIdentityConflict = func(botID string, conflict map[string]any) {
		hub.Publish("bot.identity_conflict", &botID, "error", conflict)
	}
	go manager.WatchProxies(context.Background(), 3*time.Minute)

	secretStore := secrets.New(settings.Root)
	featureRegistry := features.New(settings.Root)
	if migrated, err := features.MigratePluginSecrets(db, featureRegistry, settings.BotsDir, secretStore); err != nil {
		logger.Error("plugin secret migration failed", "error", err)
	} else if migrated > 0 {
		logger.Info("plugin secrets migrated to DPAPI", "bots", migrated)
	}
	providerService := providers.New(settings.Root, db)
	if err := providerService.Sync(); err != nil {
		logger.Warn("provider sync failed", "error", err)
	}
	if _, err := providerService.RefreshHealth(); err != nil {
		logger.Warn("provider health refresh failed", "error", err)
	}
	// The in-process Go brain replaces the Python AI service entirely.
	brain := &ai.Brain{
		DB:       db,
		Gateway:  ai.NewGateway(),
		Source:   providerService,
		Features: featureRegistry,
		Root:     settings.Root,
	}
	messagingService := messaging.New(db, hub, jobs, settings.Root, brain, logger)
	webhookService := webhooks.New(db, hub, messagingService, settings.Root, secretStore)
	if removed, err := webhooks.CleanupMediaSpool(settings.Root, 24*time.Hour); err != nil {
		logger.Warn("media spool cleanup failed", "error", err)
	} else if removed > 0 {
		logger.Info("media spool cleanup", "removed", removed)
	}
	sessions := auth.NewManager(auth.LoadSessionSecret(settings.Root), settings.HTTPS)
	outbound := sender.New(settings, db, hub, jobs, manager, featureRegistry, logger)
	// AIWorker equivalent: consumes inbound:*/ai:reply, uses the in-process Go
	// brain for the text, persists the reply and enqueues outbound:send.
	consumers := aiworker.New(db, hub, jobs, ai.NewLocalClient(brain), logger)
	consumers.Secrets = secretStore
	// Plugin execution inside the AI worker: coalescing window, per-bot
	// concurrency cap, send_image and chat_summary all resolve from the same
	// manifest registry the API lists.
	consumers.Features = featureRegistry
	// A reconnect must drain whatever arrived while the bot was offline.
	previousLogin := manager.OnLogin
	manager.OnLogin = func(botID, status, reason string) {
		previousLogin(botID, status, reason)
		if status == "connected" {
			go consumers.RequeueBacklog(botID)
		}
	}
	// Follow-up, insight refresh and escalation timers run on the Go brain.
	featureTimers := timers.New(db, hub, jobs, brain, featureRegistry, logger)

	app := api.New(settings, db, hub, jobs, manager, messagingService, webhookService,
		secretStore, brain, providerService, featureRegistry, sessions, outbound, logger)
	app.OnSetup = func(user store.Row) {
		ownerID := asString(user["id"])
		if err := boot.AssignLegacyAssets(db, ownerID); err != nil {
			logger.Warn("assign legacy assets failed", "error", err)
		}
		boot.SyncBotJSONOwners(settings, db, logger)
	}
	defenseMode := defense.New(filepath.Join(settings.Root, "data", "defense.mode"))
	watchCtx, stopWatch := context.WithCancel(context.Background())
	defer stopWatch()
	go defenseMode.Watch(watchCtx, 3*time.Second)
	app.Defense = defenseMode

	durable := outbox.New(db, jobs, logger)
	durable.Handler = func(topic string, payload []byte) error {
		if topic == "media.ingest" {
			return webhookService.HandleMediaJob(topic, payload)
		}
		return messagingService.HandleOutboxJob(topic, payload)
	}
	durable.Start(context.Background())
	outbound.Start(2)
	consumers.Start()
	featureTimers.Start()
	manager.StartMonitor()
	// Feature timers: schedule_power starts/stops bots by their GMT+7 window.
	schedule := scheduler.New(db, hub, manager, featureRegistry, logger)
	schedule.Start()
	if settings.QueueBackend != "inprocess" {
		logger.Warn("queue backend not supported by the Go control plane yet", "backend", settings.QueueBackend)
	}

	// Restart the bots the user had enabled before the restart.
	if len(recovery.DesiredRunning) > 0 {
		go func() {
			time.Sleep(500 * time.Millisecond)
			for _, botID := range recovery.DesiredRunning {
				if _, apiErr := manager.StartBot(botID); apiErr != nil {
					logger.Warn("restart bot failed", "bot_id", botID, "code", apiErr.Spec.Code)
				}
			}
		}()
	}
	recoveryData := map[string]any{
		"affected_bots":   recovery.AffectedBots,
		"failed_messages": recovery.FailedMessages,
		"desired_running": recovery.DesiredRunning,
	}
	if err := db.AddEvent(db.NewEventID(), "", "system.recovered", "info",
		"Khôi phục sau khởi động lại: "+fmt.Sprintf("%d bot, %d tin nhắn bị gián đoạn.",
			len(recovery.AffectedBots), len(recovery.FailedMessages))); err != nil {
		logger.Warn("recovery event failed", "error", err)
	}
	hub.Publish("system.recovered", nil, "info", recoveryData)

	server := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", settings.Host, settings.Port),
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		// No WriteTimeout: SSE streams are long-lived. Handlers that need it
		// set a per-response deadline with http.NewResponseController.
	}
	failures := make(chan error, 1)
	go func() {
		logger.Info("control plane listening",
			"url", fmt.Sprintf("http://%s:%d", settings.Host, settings.Port),
			"root", settings.Root, "db", settings.DatabasePath())
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failures <- err
		}
	}()

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-failures:
		return fmt.Errorf("http server: %w", err)
	case received := <-signals:
		logger.Info("shutting down", "signal", received.String())
	}

	// Close SSE streams first: http.Server.Shutdown waits for handlers, and an
	// open EventSource would otherwise burn the whole 10s budget.
	hub.Shutdown()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("graceful shutdown incomplete", "error", err)
	}
	schedule.Stop()
	featureTimers.Stop()
	consumers.Stop()
	durable.Stop()
	outbound.Stop()
	manager.Shutdown()
	_ = db.ClearStaleLocks(settings.BotsDir)
	logger.Info("control plane stopped")
	return nil
}

// buildLogger writes JSON lines to stdout and data/logs/control-plane.log.
func buildLogger(settings *config.Settings) (*slog.Logger, func(), error) {
	level := slog.LevelInfo
	switch settings.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warning", "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	logPath := filepath.Join(settings.LogDir, "control-plane.log")
	file, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("open log file: %w", err)
	}
	handler := slog.NewJSONHandler(io.MultiWriter(os.Stdout, file), &slog.HandlerOptions{Level: level})
	return slog.New(handler), func() { _ = file.Close() }, nil
}

func asString(value any) string { return jsonx.AsString(value) }
