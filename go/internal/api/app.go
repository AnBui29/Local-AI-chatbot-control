// Package api is the HTTP surface of the Go Control Plane. Every route keeps
// the request/response contract of apps/control_plane/api.py so the existing
// frontend keeps working unchanged.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/auth"
	"botcontrolplane/internal/behavior"
	"botcontrolplane/internal/botmanager"
	"botcontrolplane/internal/config"
	"botcontrolplane/internal/defense"
	"botcontrolplane/internal/features"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/messaging"
	"botcontrolplane/internal/providers"
	"botcontrolplane/internal/queue"
	"botcontrolplane/internal/realtime"
	"botcontrolplane/internal/secrets"
	"botcontrolplane/internal/store"
	"botcontrolplane/internal/webhooks"
)

// Sender is the outbound retry surface the API exposes.
type Sender interface {
	Retry(messageID string) bool
	Depth() map[string]int
}

// MailSender is the transactional email surface (verification, reset links).
// *mailer.Mailer implements it; tests substitute a capture fake.
type MailSender interface {
	Enabled() bool
	Send(to, subject, html string) error
}

// App holds every dependency of the HTTP surface.
// AIClient is the AI surface the admin handlers use. *ai.Brain implements it.
type AIClient interface {
	BookingMessage(ctx context.Context, instruction, botName, trainingText, contactName, date, timeText string) (string, string, error)
	Insight(ctx context.Context, conversationID string, force bool) (map[string]any, error)
	GenerateScenarios(ctx context.Context, trainingText, botName string, count int) (map[string]any, error)
	OptimizeTraining(ctx context.Context, text, field, botName string, resolved map[string]features.Entry) (map[string]any, error)
	OptimizeFullTraining(ctx context.Context, text, botName string, existing map[string]any, tourCatalog map[string]any, resolved map[string]features.Entry) (map[string]any, error)
	OptimizeProduct(ctx context.Context, text, botName string) (map[string]any, error)
	OptimizeServiceProducts(ctx context.Context, text, botName string) (map[string]any, error)
	DraftReply(ctx context.Context, botID, conversationID string) ([]string, error)
	Summary(ctx context.Context, botID, conversationID string, maxChars int) (map[string]any, error)
}

type App struct {
	Settings  *config.Settings
	DB        *store.DB
	Hub       *realtime.Hub
	Queue     *queue.Queue
	Manager   *botmanager.Manager
	Messages  *messaging.Service
	Webhooks  *webhooks.Service
	Secrets   *secrets.Store
	AI        AIClient
	Providers *providers.Service
	Features  *features.Registry
	Sessions  *auth.Manager
	Sender    Sender
	Logger    *slog.Logger
	Defense   *defense.Mode
	Mailer    MailSender

	limits    *requestLimits
	behavior  *behavior.Tracker
	lifecycle *lifecycleGate
	inflight  *defense.Semaphore
	stats     *defense.Stats
	index     indexCache

	// OnSetup runs after the first administrator is created so bot.json
	// ownership can be mirrored (bootstrap.sync_bot_json_owners).
	OnSetup func(store.Row)

	mux          *http.ServeMux
	started      time.Time
	loopbackBind bool
}

// New builds the HTTP application and registers every route.
func New(settings *config.Settings, db *store.DB, hub *realtime.Hub, q *queue.Queue,
	manager *botmanager.Manager, messages *messaging.Service, webhooksService *webhooks.Service,
	secretStore *secrets.Store, aiClient AIClient, providerService *providers.Service,
	featureRegistry *features.Registry, sessions *auth.Manager, sender Sender,
	logger *slog.Logger) *App {

	app := &App{
		Settings: settings, DB: db, Hub: hub, Queue: q, Manager: manager,
		Messages: messages, Webhooks: webhooksService, Secrets: secretStore,
		AI: aiClient, Providers: providerService, Features: featureRegistry,
		Sessions: sessions, Sender: sender, Logger: logger,
		limits:    newRequestLimits(),
		behavior:  behavior.NewDefault(),
		lifecycle: newLifecycleGate(),
		inflight:  defense.NewSemaphore(256),
		stats:     &defense.Stats{},
		mux:       http.NewServeMux(),
		started:   time.Now(),
	}
	app.Mailer = &mailService{app: app}
	if ip := net.ParseIP(settings.Host); ip != nil && ip.IsLoopback() {
		app.loopbackBind = true
	}
	app.registerRoutes()
	return app
}

// --- request context ------------------------------------------------------

type contextKey string

const (
	userKey      contextKey = "user"
	rawKey       contextKey = "raw_user"
	csrfKey      contextKey = "csrf"
	requestIDKey contextKey = "request_id"
)

// Ctx is what a handler receives.
type Ctx struct {
	App *App
	W   http.ResponseWriter
	R   *http.Request

	User      store.Row
	Raw       store.Row
	CSRF      string
	RequestID string

	// body is read once: handlers may ask for it after another helper already
	// consumed the request stream.
	body       map[string]any
	bodyParsed bool
}

type handler func(*Ctx) *apierr.Error

func (a *App) h(fn handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{App: a, W: w, R: r}
		c.User, _ = r.Context().Value(userKey).(store.Row)
		c.Raw, _ = r.Context().Value(rawKey).(store.Row)
		c.CSRF, _ = r.Context().Value(csrfKey).(string)
		c.RequestID, _ = r.Context().Value(requestIDKey).(string)
		// A handler bug must answer 500 like Flask's error handler instead of
		// dropping the connection (which shows up in the UI as a network error).
		var apiErr *apierr.Error
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					if a.Logger != nil {
						a.Logger.Error("request.panic", "request_id", c.RequestID,
							"path", r.URL.Path, "method", r.Method,
							"error", fmt.Sprint(recovered))
					}
					apiErr = apierr.Raise("INTERNAL_ERROR", nil)
				}
			}()
			apiErr = fn(c)
		}()
		if apiErr != nil {
			writeError(w, apiErr)
		}
	}
}

// hw wraps h with the per-user write limiter. Content mutations (scenarios,
// labels, bookings, bot create/rename/delete) are cheap to call and expensive
// to undo, so they share one sliding-window budget.
func (a *App) hw(fn handler) http.HandlerFunc {
	return a.h(func(c *Ctx) *apierr.Error {
		if userID := asString(c.User["id"]); userID != "" && !auth.AllowWrite(userID) {
			return apierr.Raise("WRITE_RATE_LIMITED", map[string]any{
				"limit": auth.MaxWritesPerMinute, "window": "1m",
			})
		}
		if botID := c.R.PathValue("bot_id"); botID != "" && !a.canEditBots(c.User) {
			return apierr.Raise("FORBIDDEN_SCOPE", map[string]any{
				"reason": "Tài khoản con không có quyền chỉnh sửa bot.",
			})
		} else if botID != "" {
			scope := "manage_bot"
			if strings.HasSuffix(c.R.URL.Path, "/ai") || strings.HasSuffix(c.R.URL.Path, "/ai-suite") {
				scope = "manage_ai"
			}
			if apiErr := a.requireBotGrantScope(c.User, botID, scope); apiErr != nil {
				return apiErr
			}
		}
		return fn(c)
	})
}

// --- routes ---------------------------------------------------------------

func (a *App) registerRoutes() {
	m := a.mux

	// Auth
	m.HandleFunc("GET /api/auth/session", a.h(a.sessionState))
	m.HandleFunc("POST /api/auth/setup", a.h(a.setup))
	m.HandleFunc("POST /api/auth/register", a.h(a.register))
	m.HandleFunc("POST /api/auth/login", a.h(a.login))
	m.HandleFunc("POST /api/auth/logout", a.h(a.logout))
	m.HandleFunc("POST /api/auth/logout-all", a.h(a.logoutAll))
	m.HandleFunc("GET /api/auth/sessions", a.h(a.listAuthSessions))
	m.HandleFunc("DELETE /api/auth/sessions/{session_id}", a.h(a.revokeAuthSession))
	m.HandleFunc("GET /api/auth/media-ticket", a.h(a.mediaTicket))
	m.HandleFunc("POST /api/auth/realtime-ticket", a.h(a.realtimeTicket))
	m.HandleFunc("POST /api/auth/password", a.h(a.changePassword))
	m.HandleFunc("POST /api/auth/forgot-password", a.h(a.forgotPassword))
	m.HandleFunc("POST /api/auth/reset-password", a.h(a.resetPassword))
	m.HandleFunc("POST /api/auth/verify-email", a.h(a.verifyEmail))
	m.HandleFunc("POST /api/auth/resend-verification", a.h(a.resendVerification))
	m.HandleFunc("PUT /api/auth/email", a.h(a.setMyEmail))

	// Bots
	m.HandleFunc("GET /api/bots", a.h(a.listBots))
	m.HandleFunc("POST /api/bots", a.hw(a.createBot))
	m.HandleFunc("GET /api/bots/{bot_id}", a.h(a.getBot))
	m.HandleFunc("PATCH /api/bots/{bot_id}", a.hw(a.patchBot))
	m.HandleFunc("DELETE /api/bots/{bot_id}", a.hw(a.deleteBot))
	m.HandleFunc("POST /api/bots/{bot_id}/start", a.hw(a.startBot))
	m.HandleFunc("PUT /api/bots/{bot_id}/login-mode", a.hw(a.setBotLoginMode))
	m.HandleFunc("POST /api/bots/{bot_id}/stop", a.hw(a.stopBot))
	m.HandleFunc("POST /api/bots/{bot_id}/restart", a.hw(a.restartBot))
	m.HandleFunc("POST /api/bots/{bot_id}/extend", a.hw(a.extendBot))
	m.HandleFunc("POST /api/bots/start-all", a.h(a.startAllBots))
	m.HandleFunc("POST /api/bots/stop-all", a.h(a.stopAllBots))
	m.HandleFunc("PATCH /api/bots/{bot_id}/ai", a.hw(a.setBotAI))
	m.HandleFunc("PUT /api/bots/{bot_id}/ai-suite", a.hw(a.setBotAISuite))
	m.HandleFunc("GET /api/bots/{bot_id}/configs", a.h(a.listBotConfigs))
	m.HandleFunc("POST /api/bots/{bot_id}/configs/{config_id}/activate", a.hw(a.activateBotConfig))
	m.HandleFunc("PATCH /api/bots/{bot_id}/configs/{config_id}", a.hw(a.renameBotConfig))
	m.HandleFunc("GET /api/bots/{bot_id}/configs/{config_id}/copy-preview", a.h(a.previewBotConfigCopy))
	m.HandleFunc("POST /api/bots/{bot_id}/configs/{config_id}/copy", a.hw(a.copyBotConfig))
	m.HandleFunc("POST /api/bots/{bot_id}/configs/copy-all", a.hw(a.copyAllBotConfigs))
	m.HandleFunc("GET /api/bots/{bot_id}/plugins", a.h(a.listBotPlugins))
	m.HandleFunc("GET /api/bots/{bot_id}/translation", a.h(a.messageTranslationConfig))
	m.HandleFunc("PATCH /api/bots/{bot_id}/plugins/{code}", a.hw(a.patchBotPlugin))
	m.HandleFunc("GET /api/bots/{bot_id}/features/blocked", a.h(a.listBlockedFeatures))
	m.HandleFunc("DELETE /api/bots/{bot_id}/features/{feature_code}/blocks/{contact_id}", a.hw(a.unblockFeatureContact))
	m.HandleFunc("DELETE /api/bots/{bot_id}/features/{feature_code}/blocks", a.hw(a.unblockFeatureContacts))
	m.HandleFunc("GET /api/bots/{bot_id}/spam-blocks", a.h(a.listSpamBlocks))
	m.HandleFunc("POST /api/bots/{bot_id}/spam-blocks/{contact_id}/unlock", a.hw(a.unlockSpamBlock))
	m.HandleFunc("GET /api/bots/{bot_id}/status", a.h(a.botStatus))
	m.HandleFunc("POST /api/bots/{bot_id}/login", a.hw(a.loginBot))
	m.HandleFunc("POST /api/bots/{bot_id}/logout", a.hw(a.logoutBot))
	m.HandleFunc("GET /api/bots/{bot_id}/qr", a.h(a.botQR))
	m.HandleFunc("POST /api/bots/{bot_id}/qr/refresh", a.hw(a.refreshQR))
	m.HandleFunc("GET /api/bots/{bot_id}/logs", a.h(a.botLogs))
	m.HandleFunc("GET /api/bots/{bot_id}/metrics", a.h(a.botMetrics))
	m.HandleFunc("GET /api/bots/{bot_id}/training", a.h(a.getTraining))
	m.HandleFunc("PATCH /api/bots/{bot_id}/training", a.hw(a.patchTraining))
	m.HandleFunc("POST /api/bots/{bot_id}/training/optimize", a.hw(a.optimizeTraining))
	m.HandleFunc("POST /api/bots/{bot_id}/training/import/optimize", a.hw(a.optimizeFullTraining))
	m.HandleFunc("POST /api/bots/{bot_id}/training/import", a.hw(a.importTraining))
	m.HandleFunc("POST /api/bots/{bot_id}/products", a.hw(a.createProduct))
	m.HandleFunc("PATCH /api/bots/{bot_id}/products/{product_id}", a.hw(a.patchProduct))
	m.HandleFunc("DELETE /api/bots/{bot_id}/products/{product_id}", a.hw(a.deleteProduct))
	m.HandleFunc("POST /api/bots/{bot_id}/products/optimize", a.hw(a.optimizeProduct))
	m.HandleFunc("POST /api/bots/{bot_id}/products/optimize-bulk", a.hw(a.optimizeProductsBulk))
	m.HandleFunc("POST /api/bots/{bot_id}/products/import", a.hw(a.importProducts))
	m.HandleFunc("POST /api/bots/{bot_id}/transfer", a.hw(a.transferBot))
	m.HandleFunc("GET /api/bots/{bot_id}/messenger", a.h(a.getMessengerConfig))
	m.HandleFunc("PUT /api/bots/{bot_id}/messenger", a.hw(a.putMessengerConfig))
	m.HandleFunc("DELETE /api/bots/{bot_id}/messenger", a.hw(a.deleteMessengerConfig))
	m.HandleFunc("POST /api/bots/{bot_id}/messenger/test", a.h(a.testMessenger))
	m.HandleFunc("POST /api/bots/{bot_id}/messenger/subscribe", a.hw(a.subscribeMessenger))
	m.HandleFunc("POST /api/bots/{bot_id}/messenger/pages", a.h(a.resolveMessengerPages))
	m.HandleFunc("POST /api/bots/{bot_id}/messenger/connect-page", a.hw(a.connectFacebookPage))
	m.HandleFunc("GET /api/facebook/pages", a.h(a.listFacebookPages))
	m.HandleFunc("POST /api/facebook/pages", a.h(a.listFacebookPages))
	m.HandleFunc("GET /api/features", a.h(a.listFeatures))
	m.HandleFunc("GET /api/meta/countries", a.h(a.listCountries))
	m.HandleFunc("GET /api/platforms/capabilities", a.h(a.platformCapabilities))

	// Operator quick messages ("kịch bản").
	m.HandleFunc("GET /api/scenarios", a.h(a.listScenarios))
	m.HandleFunc("POST /api/scenarios", a.hw(a.createScenario))
	m.HandleFunc("GET /api/sub-accounts", a.h(a.listSubAccounts))
	m.HandleFunc("POST /api/sub-accounts", a.hw(a.createSubAccount))
	m.HandleFunc("PATCH /api/sub-accounts/{user_id}", a.hw(a.patchSubAccount))
	m.HandleFunc("DELETE /api/sub-accounts/{user_id}", a.hw(a.deleteSubAccount))
	m.HandleFunc("POST /api/sub-accounts/{user_id}/approve", a.hw(a.approveSubAccount))
	m.HandleFunc("PUT /api/users/{user_id}/sub-limit", a.hw(a.setSubLimit))
	m.HandleFunc("POST /api/scenarios/generate", a.hw(a.generateScenarios))
	m.HandleFunc("PATCH /api/scenarios/{scenario_id}", a.hw(a.patchScenario))
	m.HandleFunc("DELETE /api/scenarios/{scenario_id}", a.hw(a.deleteScenario))

	// Customer analytics, fixed labels and scheduled bookings.
	m.HandleFunc("GET /api/customer-labels", a.h(a.listCustomerLabels))
	m.HandleFunc("POST /api/customer-labels", a.hw(a.createCustomerLabel))
	m.HandleFunc("GET /api/customer-labels/one", a.h(a.getCustomerLabels))
	m.HandleFunc("PUT /api/customer-labels", a.hw(a.setCustomerLabels))
	m.HandleFunc("PUT /api/customer-labels/{code}", a.hw(a.renameCustomerLabel))
	m.HandleFunc("DELETE /api/customer-labels/{code}", a.hw(a.deleteCustomerLabel))
	m.HandleFunc("GET /api/analytics/customers", a.h(a.customerAnalytics))
	m.HandleFunc("GET /api/bookings", a.h(a.listBookings))
	m.HandleFunc("POST /api/bookings", a.hw(a.createBooking))
	m.HandleFunc("POST /api/bookings/draft", a.hw(a.draftBookingMessage))
	m.HandleFunc("POST /api/bookings/{booking_id}/cancel", a.hw(a.cancelBooking))
	m.HandleFunc("POST /api/bookings/batches/{batch_id}/resume", a.hw(a.resumeBookingBatch))
	m.HandleFunc("POST /api/bookings/batches/{batch_id}/cancel", a.hw(a.cancelBookingBatch))

	// Conversations and messages
	m.HandleFunc("GET /api/conversations", a.h(a.listConversations))
	m.HandleFunc("GET /api/conversations/{conversation_id}", a.h(a.getConversation))
	m.HandleFunc("GET /api/conversations/{conversation_id}/messages", a.h(a.listMessages))
	m.HandleFunc("POST /api/conversations/{conversation_id}/messages", a.h(a.sendManual))
	m.HandleFunc("POST /api/conversations/{conversation_id}/read", a.h(a.markRead))
	m.HandleFunc("POST /api/conversations/{conversation_id}/unread", a.h(a.markUnread))
	m.HandleFunc("PATCH /api/conversations/{conversation_id}/ai", a.h(a.setConversationAI))
	m.HandleFunc("PATCH /api/conversations/{conversation_id}/chat-block", a.h(a.setConversationChatBlock))
	m.HandleFunc("POST /api/conversations/{conversation_id}/state", a.h(a.setConversationState))
	m.HandleFunc("GET /api/conversations/{conversation_id}/summary", a.h(a.conversationSummary))
	m.HandleFunc("POST /api/conversations/{conversation_id}/summary", a.h(a.refreshConversationSummary))
	m.HandleFunc("GET /api/conversations/{conversation_id}/suggestions", a.h(a.conversationSuggestions))
	m.HandleFunc("POST /api/conversations/{conversation_id}/ai-reply", a.h(a.sendAIReply))
	m.HandleFunc("GET /api/conversations/{conversation_id}/profile", a.h(a.getContactProfile))
	m.HandleFunc("PATCH /api/conversations/{conversation_id}/profile", a.h(a.patchContactProfile))
	m.HandleFunc("POST /api/conversations/{conversation_id}/retry-ai", a.h(a.retryAI))
	m.HandleFunc("GET /api/conversations/{conversation_id}/insight", a.h(a.getInsight))
	m.HandleFunc("PATCH /api/conversations/{conversation_id}/insight", a.h(a.setInsight))
	m.HandleFunc("POST /api/conversations/{conversation_id}/insight/refresh", a.h(a.refreshInsight))
	m.HandleFunc("POST /api/conversations/{conversation_id}/escalation/resolve", a.h(a.resolveEscalation))
	m.HandleFunc("DELETE /api/labels/{label_id}", a.hw(a.deleteLabel))
	m.HandleFunc("POST /api/messages/{message_id}/retry", a.h(a.retryMessage))
	m.HandleFunc("POST /api/messages/{message_id}/hide", a.hw(a.hideMessage))
	m.HandleFunc("POST /api/messages/{message_id}/revoke", a.hw(a.revokeMessage))
	m.HandleFunc("POST /api/messages/{message_id}/react", a.hw(a.reactMessage))
	m.HandleFunc("POST /api/messages/{message_id}/translate", a.h(a.translateMessage))
	m.HandleFunc("POST /api/messages/{message_id}/translation", a.h(a.setMessageTranslationVisibility))
	m.HandleFunc("POST /api/messages/{message_id}/seen", a.hw(a.seenMessage))
	m.HandleFunc("POST /api/conversations/{conversation_id}/typing", a.hw(a.sendTyping))
	m.HandleFunc("POST /api/media", a.h(a.uploadMedia))
	m.HandleFunc("GET /api/media/{reference...}", a.h(a.getMedia))

	// Providers and assist AI
	m.HandleFunc("GET /api/provider-options", a.h(a.providerOptions))
	m.HandleFunc("GET /api/providers", a.h(a.listProviders))
	m.HandleFunc("POST /api/providers", a.h(a.createProvider))
	m.HandleFunc("PATCH /api/providers/{provider_id}", a.h(a.patchProvider))
	m.HandleFunc("DELETE /api/providers/{provider_id}", a.h(a.deleteProvider))
	m.HandleFunc("PUT /api/providers/{provider_id}/key", a.h(a.setProviderKey))
	m.HandleFunc("DELETE /api/providers/{provider_id}/key", a.h(a.deleteProviderKey))
	m.HandleFunc("POST /api/providers/{provider_id}/test", a.h(a.testProvider))
	m.HandleFunc("POST /api/providers/models", a.h(a.providerModels))
	m.HandleFunc("PUT /api/providers/order", a.h(a.reorderProviders))
	m.HandleFunc("POST /api/providers/order/undo", a.h(a.undoProviderOrder))
	m.HandleFunc("GET /api/providers/health", a.h(a.providerHealth))
	m.HandleFunc("GET /api/assist", a.h(a.getAssist))
	m.HandleFunc("PUT /api/assist", a.h(a.putAssist))
	m.HandleFunc("POST /api/assist/test", a.h(a.testAssist))
	m.HandleFunc("POST /api/assist/models", a.h(a.assistModels))
	m.HandleFunc("POST /api/assist/rewrite", a.h(a.rewriteAssist))

	// Announcement board (admin-managed; /active is readable by all users).
	m.HandleFunc("GET /api/announcements", a.h(a.listAnnouncements))
	m.HandleFunc("GET /api/announcements/active", a.h(a.listActiveAnnouncements))
	m.HandleFunc("GET /api/announcements/history", a.h(a.listAnnouncementHistory))
	m.HandleFunc("POST /api/announcements", a.hw(a.createAnnouncement))
	m.HandleFunc("POST /api/announcements/{announcement_id}/claim-tokens", a.hw(a.claimAnnouncementTokens))
	m.HandleFunc("PATCH /api/announcements/{announcement_id}", a.hw(a.patchAnnouncement))
	m.HandleFunc("DELETE /api/announcements/{announcement_id}", a.hw(a.deleteAnnouncement))

	// Access grants
	m.HandleFunc("GET /api/access", a.h(a.listAccess))
	m.HandleFunc("POST /api/access", a.h(a.createAccess))
	m.HandleFunc("DELETE /api/access/{grant_id}", a.h(a.revokeAccess))

	// Users
	m.HandleFunc("GET /api/users", a.h(a.listUsers))
	m.HandleFunc("POST /api/users", a.h(a.createUser))
	m.HandleFunc("PATCH /api/users/{user_id}", a.h(a.patchUser))
	m.HandleFunc("DELETE /api/users/{user_id}", a.h(a.deleteUser))
	m.HandleFunc("POST /api/users/{user_id}/password", a.h(a.resetUserPassword))
	m.HandleFunc("POST /api/users/{user_id}/reset-email", a.h(a.adminSendResetEmail))
	m.HandleFunc("POST /api/users/{user_id}/unlock", a.h(a.unlockUser))
	m.HandleFunc("POST /api/users/{user_id}/unblock-clicks", a.h(a.unblockClickAbuse))
	m.HandleFunc("GET /api/users/{user_id}/license", a.h(a.getUserLicense))
	m.HandleFunc("GET /api/users/{user_id}/access", a.h(a.listUserAccess))
	m.HandleFunc("PUT /api/users/{user_id}/access", a.h(a.putUserAccess))
	m.HandleFunc("POST /api/users/{user_id}/tokens", a.h(a.grantUserTokens))
	m.HandleFunc("PUT /api/users/{user_id}/plan", a.h(a.setUserPlan))
	m.HandleFunc("PUT /api/users/{user_id}/catalog-tier", a.h(a.setUserCatalogTier))
	m.HandleFunc("GET /api/license", a.h(a.getMyLicense))
	m.HandleFunc("GET /api/me/proxies", a.h(a.listMyProxies))
	m.HandleFunc("POST /api/me/proxies", a.hw(a.createMyProxy))
	m.HandleFunc("POST /api/me/proxies/{proxy_id}/check", a.hw(a.checkMyProxy))
	m.HandleFunc("PUT /api/me/proxies/{proxy_id}", a.hw(a.updateMyProxy))
	m.HandleFunc("DELETE /api/me/proxies/{proxy_id}", a.hw(a.deleteMyProxy))
	m.HandleFunc("GET /api/admin/proxies", a.h(a.listAdminProxies))
	m.HandleFunc("GET /api/admin/proxies/credentials", a.h(a.adminProxyCredentials))
	m.HandleFunc("POST /api/billing/checkin", a.h(a.claimDailyCheckin))
	m.HandleFunc("POST /api/billing/plans/purchase", a.h(a.purchasePlan))
	m.HandleFunc("POST /api/billing/bot-slots/purchase", a.h(a.purchaseBotSlots))
	m.HandleFunc("POST /api/security/send-guards/{guard_id}/unlock", a.h(a.unlockSendGuard))
	m.HandleFunc("POST /api/security/click-abuse", a.h(a.reportClickAbuse))
	m.HandleFunc("POST /api/security/behavior", a.h(a.reportBehaviorClick))
	m.HandleFunc("GET /api/admin/token-prices", a.h(a.listTokenPrices))
	m.HandleFunc("PUT /api/admin/token-prices", a.h(a.putTokenPrices))
	m.HandleFunc("GET /api/admin/mail-settings", a.h(a.getMailSettings))
	m.HandleFunc("PUT /api/admin/mail-settings", a.h(a.putMailSettings))
	m.HandleFunc("GET /api/admin/payment-settings", a.h(a.getPaymentSettings))
	m.HandleFunc("PUT /api/admin/payment-settings", a.h(a.putPaymentSettings))
	m.HandleFunc("GET /api/admin/facebook-app", a.h(a.getFacebookApp))
	m.HandleFunc("PUT /api/admin/facebook-app", a.h(a.putFacebookApp))
	m.HandleFunc("POST /api/admin/facebook-app/test", a.h(a.testFacebookApp))
	m.HandleFunc("GET /api/admin/platform-identities", a.h(a.listPlatformIdentities))
	m.HandleFunc("DELETE /api/admin/platform-identities/{identity_id}", a.hw(a.releasePlatformIdentity))
	m.HandleFunc("GET /api/payment-info", a.h(a.paymentInfo))
	m.HandleFunc("POST /api/payment-requests", a.h(a.createPaymentRequest))
	m.HandleFunc("GET /api/payment-requests", a.h(a.listMyPaymentRequests))
	m.HandleFunc("GET /api/admin/payment-requests", a.h(a.listPaymentRequests))
	m.HandleFunc("POST /api/admin/payment-requests/{request_id}/review", a.h(a.reviewPaymentRequest))

	// Webhooks
	m.HandleFunc("GET /api/webhooks/messenger", a.h(a.verifyMessenger))
	m.HandleFunc("POST /api/webhooks/messenger", a.h(a.receiveMessenger))
	m.HandleFunc("GET /api/webhooks/messenger/app", a.h(a.verifyMessengerApp))
	m.HandleFunc("POST /api/webhooks/messenger/app", a.h(a.receiveMessengerApp))
	m.HandleFunc("POST /api/webhooks/zalo", a.h(a.receiveZalo))
	m.HandleFunc("POST /api/webhooks/whatsapp", a.h(a.receiveWhatsApp))
	m.HandleFunc("POST /api/webhooks/whatsapp/gowa", a.h(a.receiveGOWAWebhook))

	// Events, SSE and metrics
	m.HandleFunc("GET /api/events", a.h(a.listEvents))
	m.HandleFunc("GET /api/events/stream", a.h(a.streamEvents))
	m.HandleFunc("GET /api/metrics", a.h(a.systemStats))

	// Frontend and unknown API paths.
	m.HandleFunc("/api/", a.h(a.apiNotFound))
	m.HandleFunc("/", a.serveFrontend)
}

// --- middleware -----------------------------------------------------------

var openAPIPaths = map[string]bool{
	"/api/auth/session":         true,
	"/api/auth/login":           true,
	"/api/auth/setup":           true,
	"/api/auth/register":        true,
	"/api/auth/forgot-password": true,
	"/api/auth/reset-password":  true,
	"/api/auth/verify-email":    true,
}

var safeMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodOptions: true,
}

// ServeHTTP applies the same guard order as the Python app: same-origin,
// authentication, CSRF, admin-only prefixes, then resource ownership. Before
// that it applies two cheap load guards — per-IP rate limiting and a global
// in-flight cap — so a flood is shed with 429/503 instead of exhausting the DB.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	recorder := &responseRecorder{ResponseWriter: w, status: http.StatusOK}
	requestID := jsonx.NewID("req")
	recorder.Header().Set("X-Request-ID", requestID)
	a.setSecurityHeaders(recorder, r)
	r = r.WithContext(context.WithValue(r.Context(), writerKey, recorder))
	r = r.WithContext(context.WithValue(r.Context(), requestIDKey, requestID))
	path := r.URL.Path
	ip := a.clientIP(r)

	a.stats.Requests.Add(1)

	// Webhooks are signed by the platform and must not be rate-limited per IP:
	// Meta/Zalo retry from a shared egress range and would be blocked.
	if !strings.HasPrefix(path, "/api/webhooks/") {
		allowed, retry := a.limits.AllowRequest(ip, path, a.attackMode())
		if !allowed {
			a.stats.RejectedIP.Add(1)
			recorder.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			writeError(recorder, apierr.Raise("API_RATE_LIMITED", map[string]any{
				"retry_after": int(retry.Seconds()),
			}))
			return
		}
	}

	// Streaming responses hold a slot for minutes, so they use their own caps
	// (Hub already enforces 5 streams per user).
	if !isStreamingPath(path) {
		if !a.inflight.TryAcquire() {
			a.stats.RejectedGlobal.Add(1)
			recorder.Header().Set("Retry-After", "2")
			writeError(recorder, apierr.Raise("SERVICE_UNAVAILABLE", nil))
			return
		}
		defer a.inflight.Release()
	}

	if strings.HasPrefix(path, "/api/") || path == "/api" {
		updated, apiErr := a.guard(r)
		if apiErr != nil {
			writeError(recorder, apiErr)
			return
		}
		r = updated
	}
	release, apiErr := a.observeBehavior(r, recorder)
	if release != nil {
		defer release()
	}
	if apiErr != nil {
		writeError(recorder, apiErr)
		return
	}
	a.mux.ServeHTTP(recorder, r)
}

// attackMode reports whether defense mode is active. It is nil-safe because
// many tests build an App without wiring a *defense.Mode.
func (a *App) attackMode() bool {
	return a.Defense != nil && a.Defense.Active()
}

// beginLifecycle rejects a second start/login/restart for the same bot while
// the first command is still running. It is nil-safe for test Apps.
func (a *App) beginLifecycle(botID string) (func(), *apierr.Error) {
	if a.lifecycle == nil {
		return func() {}, nil
	}
	if !a.lifecycle.tryAcquire(botID) {
		return nil, apierr.Raise("BOT_ACTION_PENDING", map[string]any{"bot_id": botID})
	}
	return func() { a.lifecycle.release(botID) }, nil
}

// allowRegistration reports whether self-service registration is open. Defense
// mode closes it without a restart, so the UI can hide the form immediately.
func (a *App) allowRegistration() bool {
	return a.Settings.AllowRegistration && !a.attackMode()
}

func isStreamingPath(path string) bool {
	return path == "/api/events/stream" || strings.HasPrefix(path, "/api/media/")
}

func isHeavyPath(path string) bool {
	return strings.HasPrefix(path, "/api/ai/") || strings.HasPrefix(path, "/api/assist") || path == "/api/metrics"
}

func (a *App) guard(r *http.Request) (*http.Request, *apierr.Error) {
	path := r.URL.Path
	webhook := strings.HasPrefix(path, "/api/webhooks/")
	if !webhook {
		if apiErr := a.checkOrigin(a.Settings.PublicOrigin, r); apiErr != nil {
			return r, apiErr
		}
	}
	if webhook || openAPIPaths[path] {
		return r, nil
	}
	count, err := a.DB.CountUsers()
	if err != nil {
		return r, apierr.Unexpected(err)
	}
	if count == 0 {
		return r, apierr.Raise("SETUP_REQUIRED", nil)
	}
	// <img>/<video> and EventSource cannot send X-Device-* headers. They use
	// short-lived, session-bound tickets minted by an authenticated fetch.
	if r.Method == http.MethodGet {
		kind := ""
		switch {
		case path == "/api/events/stream":
			kind = "stream"
		case strings.HasPrefix(path, "/api/media/"):
			kind = "media"
		case strings.HasPrefix(path, "/api/bots/") && strings.HasSuffix(path, "/qr"):
			kind = "media"
		}
		if kind != "" {
			session, raw, used, apiErr := a.ticketSession(r, kind)
			if apiErr != nil {
				return r, apiErr
			}
			if used {
				r = r.WithContext(context.WithValue(r.Context(), userKey, auth.PublicUser(raw)))
				r = r.WithContext(context.WithValue(r.Context(), rawKey, raw))
				r = r.WithContext(context.WithValue(r.Context(), csrfKey, session.CSRF))
				r = r.WithContext(context.WithValue(r.Context(), sessionKey, session))
				return r, nil
			}
		}
	}
	session, raw, apiErr := a.sessionUser(r)
	if apiErr != nil {
		return r, apiErr
	}
	if raw == nil {
		return r, apierr.Raise("AUTH_REQUIRED", nil)
	}
	if !safeMethods[r.Method] {
		provided := r.Header.Get("X-CSRF-Token")
		if session.CSRF == "" || !auth.SecureEqual(provided, session.CSRF) {
			return r, apierr.Raise("CSRF_INVALID", nil)
		}
	}
	r = r.WithContext(context.WithValue(r.Context(), userKey, auth.PublicUser(raw)))
	r = r.WithContext(context.WithValue(r.Context(), rawKey, raw))
	r = r.WithContext(context.WithValue(r.Context(), csrfKey, session.CSRF))
	r = r.WithContext(context.WithValue(r.Context(), sessionKey, session))

	// A click-abuse block is account-scoped and survives logout, IP changes and
	// device changes. Only the session read and logout stay open so the browser
	// can render the block screen or end the session. Bots run outside this
	// request path and keep working.
	if asBool(raw["click_blocked"]) && asString(raw["role"]) != "admin" && path != "/api/auth/logout" && path != "/api/auth/logout-all" {
		return r, apierr.Raise("USER_BLOCKED", map[string]any{
			"reason":     "Tài khoản đã bị tạm chặn do vượt giới hạn thao tác. Liên hệ quản trị viên để được mở chặn.",
			"detail":     asString(raw["click_block_reason"]),
			"violations": asInt(raw["click_violations"]),
		})
	}

	// Admin-only prefixes. A signed-in user may read their own license/access.
	isAdmin := asString(raw["role"]) == "admin"

	// Defense mode sheds expensive endpoints for everyone but administrators.
	if a.attackMode() && !isAdmin && isHeavyPath(path) {
		return r, apierr.Raise("SERVICE_UNAVAILABLE", map[string]any{"reason": "defense_mode"})
	}

	selfLicenseRead := false
	if !isAdmin && r.Method == http.MethodGet && strings.HasPrefix(path, "/api/users/") {
		tail := strings.TrimPrefix(path, "/api/users/")
		parts := strings.Split(tail, "/")
		if len(parts) == 2 && parts[0] == asString(raw["id"]) && (parts[1] == "license" || parts[1] == "access") {
			selfLicenseRead = true
		}
	}
	announcementRead := r.Method == http.MethodGet &&
		(path == "/api/announcements/active" || path == "/api/announcements/history")
	announcementClaim := r.Method == http.MethodPost &&
		strings.HasPrefix(path, "/api/announcements/") && strings.HasSuffix(path, "/claim-tokens")
	if !isAdmin && !selfLicenseRead && !announcementRead && !announcementClaim && (strings.HasPrefix(path, "/api/access") ||
		strings.HasPrefix(path, "/api/announcements") ||
		strings.HasPrefix(path, "/api/providers") ||
		strings.HasPrefix(path, "/api/users") ||
		strings.HasPrefix(path, "/api/admin") ||
		path == "/api/metrics" ||
		(path == "/api/assist" || (strings.HasPrefix(path, "/api/assist/") && path != "/api/assist/rewrite"))) {
		return r, apierr.Raise("FORBIDDEN", nil)
	}

	// Resource ownership: unauthorized ids answer 404, never 403.
	if apiErr := a.guardOwnership(r, raw); apiErr != nil {
		return r, apiErr
	}

	// Sliding session expiry, matching SESSION_REFRESH_EACH_REQUEST.
	a.writeSessionCookie(r, session)
	return r, nil
}

func (a *App) guardOwnership(r *http.Request, user store.Row) *apierr.Error {
	path := r.URL.Path
	if strings.HasPrefix(path, "/api/bots/") {
		tail := strings.TrimPrefix(path, "/api/bots/")
		botID := strings.SplitN(tail, "/", 2)[0]
		if botID != "" && botID != "start-all" && botID != "stop-all" {
			_, err := a.requireBotAccess(user, botID)
			return err
		}
		return nil
	}
	if strings.HasPrefix(path, "/api/conversations/") {
		tail := strings.TrimPrefix(path, "/api/conversations/")
		conversationID := strings.SplitN(tail, "/", 2)[0]
		if conversationID != "" {
			_, err := a.requireConversationAccess(user, conversationID)
			return err
		}
		return nil
	}
	if strings.HasPrefix(path, "/api/messages/") {
		tail := strings.TrimPrefix(path, "/api/messages/")
		messageID := strings.SplitN(tail, "/", 2)[0]
		if messageID != "" {
			message, err := a.DB.GetMessage(messageID)
			if err != nil {
				return apierr.Unexpected(err)
			}
			if message == nil {
				return apierr.Raise("MESSAGE_NOT_FOUND", nil)
			}
			_, apiErr := a.requireConversationAccess(user, asString(message["conversation_id"]))
			return apiErr
		}
		return nil
	}
	if strings.HasPrefix(path, "/api/labels/") {
		tail := strings.TrimPrefix(path, "/api/labels/")
		labelID := strings.SplitN(tail, "/", 2)[0]
		if labelID != "" {
			label, err := a.DB.GetConversationLabel(labelID)
			if err != nil {
				return apierr.Unexpected(err)
			}
			if label == nil {
				return apierr.Raise("LABEL_NOT_FOUND", nil)
			}
			_, apiErr := a.requireConversationAccess(user, asString(label["conversation_id"]))
			return apiErr
		}
	}
	return nil
}

// checkOrigin rejects cross-site API calls, mirroring install_security.
func (a *App) checkOrigin(publicOrigin string, r *http.Request) *apierr.Error {
	origin := r.Header.Get("Origin")
	if origin != "" {
		parsed, err := url.Parse(origin)
		if origin == "null" || err != nil || parsed.Host == "" {
			return apierr.Raise("ORIGIN_NOT_ALLOWED", nil)
		}
		if parsed.Host != r.Host && (publicOrigin == "" || strings.TrimRight(origin, "/") != publicOrigin) {
			return apierr.Raise("ORIGIN_NOT_ALLOWED", nil)
		}
	}
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return apierr.Raise("ORIGIN_NOT_ALLOWED", nil)
	}
	return nil
}

var csp = "default-src 'self'; " +
	"script-src 'self'; " +
	"worker-src 'self' blob:; " +
	"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
	"font-src 'self' data: https://fonts.gstatic.com; " +
	"img-src 'self' data: blob: https:; " +
	"media-src 'self' blob:; " +
	"connect-src 'self'; " +
	"frame-src 'none'; " +
	"object-src 'none'; " +
	"base-uri 'self'; " +
	"form-action 'self'; " +
	"frame-ancestors 'none'"

func (a *App) setSecurityHeaders(w *responseRecorder, r *http.Request) {
	header := w.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	header.Set("Content-Security-Policy", csp)
	if r.TLS != nil || a.Settings.HTTPS {
		header.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
	if strings.HasPrefix(r.URL.Path, "/api/") && header.Get("Cache-Control") == "" {
		header.Set("Cache-Control", "no-store")
	}
}

// --- session helpers ------------------------------------------------------

const sessionKey contextKey = "session"

// writerFor returns the response writer stored on the request by ServeHTTP.
func (a *App) writerFor(r *http.Request) http.ResponseWriter {
	if w, ok := r.Context().Value(writerKey).(*responseRecorder); ok {
		return w
	}
	return http.ResponseWriter(nil)
}

const writerKey contextKey = "writer"

// --- small shared helpers -------------------------------------------------

func asString(value any) string { return jsonx.AsString(value) }

func asInt(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		parsed, _ := parseInt(typed)
		return parsed
	}
	return 0
}

func parseInt(value string) (int, error) {
	result := 0
	if value == "" {
		return 0, errors.New("empty")
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return 0, errors.New("invalid")
		}
		result = result*10 + int(char-'0')
	}
	return result, nil
}

func asBool(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case int64:
		return typed != 0
	case float64:
		return typed != 0
	case string:
		return typed == "1" || typed == "true" || typed == "yes"
	}
	return false
}

func (a *App) publicBot(bot store.Row, isAdmin bool) store.Row {
	if bot == nil {
		return nil
	}
	out := store.Row{}
	for key, value := range bot {
		out[key] = value
	}
	// Plugin configs may contain write-only secrets. The dedicated plugin
	// endpoint returns the redacted shape; never copy the raw JSON to a bot or
	// conversation response.
	delete(out, "plugins_json")
	// Identity and conflict are exposed as parsed objects on the detail/status
	// endpoints; the raw JSON column must not leak into list payloads.
	delete(out, "identity_conflict")
	if !isAdmin {
		delete(out, "owner_id")
		delete(out, "owner_username")
		delete(out, "owner_display_name")
		delete(out, "worker_port")
	}
	return out
}

func isLoopbackAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func (a *App) clientIP(r *http.Request) string {
	// A local reverse proxy connects from loopback; the header is trustworthy only then.
	if a.Settings.TrustProxyHeaders && a.loopbackBind && isLoopbackAddr(r.RemoteAddr) {
		if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		if r.RemoteAddr != "" {
			return r.RemoteAddr
		}
		return "unknown"
	}
	return host
}
