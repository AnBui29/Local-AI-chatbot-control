package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// Billing is intentionally small: one account per user, an append-only token
// ledger, and a free bucket topped up by the daily check-in. Paid tokens are
// granted by an admin and do not expire in the first release.
var (
	ErrInsufficientTokens     = errors.New("insufficient tokens")
	ErrInsufficientPaidTokens = errors.New("insufficient paid tokens")
	ErrBillingUserMissing     = errors.New("billing user not found")
	ErrDailyCheckinPaidPlan   = errors.New("daily check-in is not available on a paid plan")
	ErrPlanInvalid            = errors.New("invalid plan")
	ErrPlanDowngradeBlocked   = errors.New("cannot downgrade an active plan")
	ErrBotSlotsInvalid        = errors.New("invalid bot slot quantity")
)

const (
	DailyCheckinAmount = 10.0
	InitialFreeTokens  = 50.0
	// One token is sold for 100 VND. Plans and add-ons are priced in tokens so
	// a prepaid balance can pay for a plan, extra bot slots and AI usage alike.
	TokenValueVND            = 100
	PlanDurationDays         = 30
	PlanTokenPriceStarter    = 3000
	PlanTokenPriceGrowth     = 6000
	PlanTokenPriceEnterprise = 10000
	ExtraBotSlotTokens       = 3000
	ExtraBotSlotDays         = 30
	MaxBotSlotsPerPurchase   = 50
	dailyCheckinPrefix       = "daily_checkin:"
	dailyCheckinReason       = "daily_checkin"
	planPurchaseReason       = "plan_purchase"
	botSlotPurchaseReason    = "bot_slot_purchase"
)

// PlanTokenPrice is the 30-day price in tokens. Unknown plans return 0 so
// callers can reject them before touching a balance.
func PlanTokenPrice(plan string) int {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "starter":
		return PlanTokenPriceStarter
	case "growth":
		return PlanTokenPriceGrowth
	case "enterprise":
		return PlanTokenPriceEnterprise
	default:
		return 0
	}
}

// PlanRank orders the paid plans so an active higher plan cannot be replaced
// by a cheaper one without an explicit downgrade.
func PlanRank(plan string) int {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "starter":
		return 1
	case "growth":
		return 2
	case "enterprise":
		return 3
	default:
		return 0
	}
}

type PlanLimits struct {
	MaxBots            int
	MaxActiveCustomers int
	MaxTotalCustomers  int
	AISuiteBots        int
	APIKeys            int
	// AILanes caps how many AI replies a bot owner can run concurrently
	// (ai_concurrency.max_concurrent). -1 means unlimited (admins).
	AILanes int
	// NewCustomersPerDay caps first-time contacts only. Returning customers do
	// not consume this quota.
	NewCustomersPerDay int
	// MaxProducts and MaxAddons cap the per-bot training catalogue. MaxAddons
	// counts accompanying services across all products of the bot.
	// -1 means unlimited (admin accounts).
	MaxProducts int
	MaxAddons   int
	// MaxAddonsPerProduct caps accompanying services on a single product.
	MaxAddonsPerProduct int
}

// MaxAddonsPerProduct caps accompanying services attached to one product.
// The plan-level MaxAddons still caps the total across the whole bot.
const MaxAddonsPerProduct = 10

// Catalog tiers are sold with the token packs. Limits use the larger value
// between the software plan and the purchased pack, so buying a bigger pack
// never removes capacity and downgrading a plan never locks existing data.
var catalogTierLimits = map[string]struct {
	Products int
	Addons   int
}{
	"basic":    {Products: 30, Addons: 10},
	"pro":      {Products: 60, Addons: 30},
	"business": {Products: 150, Addons: 50},
}

func ValidCatalogTier(tier string) bool {
	if tier == "" {
		return true
	}
	_, ok := catalogTierLimits[strings.ToLower(strings.TrimSpace(tier))]
	return ok
}

func applyCatalogTier(limits *PlanLimits, tier string) {
	tier = strings.ToLower(strings.TrimSpace(tier))
	entry, ok := catalogTierLimits[tier]
	if !ok || limits == nil {
		return
	}
	if limits.MaxProducts >= 0 && entry.Products > limits.MaxProducts {
		limits.MaxProducts = entry.Products
	}
	if limits.MaxAddons >= 0 && entry.Addons > limits.MaxAddons {
		limits.MaxAddons = entry.Addons
	}
	if limits.MaxProducts == 0 {
		limits.MaxProducts = entry.Products
	}
	if limits.MaxAddons == 0 {
		limits.MaxAddons = entry.Addons
	}
}

// SetCatalogTier stores the pack tier bought with the token pack. An empty
// tier leaves the software-plan limits as-is.
func (db *DB) SetCatalogTier(userID, tier string) error {
	tier = strings.ToLower(strings.TrimSpace(tier))
	if !ValidCatalogTier(tier) {
		return fmt.Errorf("invalid catalog tier")
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return err
	}
	_, err := db.Exec("UPDATE billing_accounts SET catalog_tier = ?, updated_at = ? WHERE user_id = ?",
		tier, billingNow().Format(jsonx.TimeFormat), userID)
	return err
}

// UnlimitedPlanLimits is used for admins. Keeping every cap in one place makes
// it impossible to add a new limit and forget the admin bypass.
func UnlimitedPlanLimits() PlanLimits {
	return PlanLimits{
		MaxBots: -1, MaxActiveCustomers: -1, MaxTotalCustomers: -1,
		AISuiteBots: -1, APIKeys: -1, AILanes: -1, NewCustomersPerDay: -1,
		MaxProducts: -1, MaxAddons: -1, MaxAddonsPerProduct: -1,
	}
}

func PlanLimitsFor(plan string) PlanLimits {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "starter":
		// 3.000 token / 30 ngày · 1 bot · 1 luồng AI · 20 khách mới mỗi ngày.
		return PlanLimits{MaxBots: 1, MaxActiveCustomers: 150, MaxTotalCustomers: 1500,
			AISuiteBots: -1, APIKeys: 2, AILanes: 1, NewCustomersPerDay: 20,
			MaxProducts: 30, MaxAddons: 10, MaxAddonsPerProduct: MaxAddonsPerProduct}
	case "growth":
		// 6.000 token / 30 ngày · 3 bot · 4 luồng AI · 40 khách mới mỗi ngày.
		return PlanLimits{MaxBots: 3, MaxActiveCustomers: 500, MaxTotalCustomers: 5000,
			AISuiteBots: -1, APIKeys: 10, AILanes: 4, NewCustomersPerDay: 40,
			MaxProducts: 60, MaxAddons: 30, MaxAddonsPerProduct: MaxAddonsPerProduct}
	case "enterprise":
		// 10.000 token / 30 ngày · 6 bot · 4 luồng AI · 60 khách mới mỗi ngày.
		// Keep the historical unlimited customer slots; the daily first-contact
		// quota is the limit this tier is sold on.
		return PlanLimits{MaxBots: 6, MaxActiveCustomers: -1, MaxTotalCustomers: -1,
			AISuiteBots: -1, APIKeys: 25, AILanes: 4, NewCustomersPerDay: 60,
			MaxProducts: 150, MaxAddons: 50, MaxAddonsPerProduct: MaxAddonsPerProduct}
	default:
		return PlanLimits{MaxBots: 1, MaxActiveCustomers: 15, MaxTotalCustomers: 150,
			AISuiteBots: 0, APIKeys: 0, AILanes: 1, NewCustomersPerDay: 5,
			MaxProducts: 30, MaxAddons: 10, MaxAddonsPerProduct: MaxAddonsPerProduct}
	}
}

func ICT() *time.Location { return time.FixedZone("ICT", 7*3600) }

// nextMidnightICT is the daily boundary for the free check-in. The value is
// always server-side: a client cannot move the date by changing its clock.
func nextMidnightICT(now time.Time) time.Time {
	local := now.In(ICT())
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, ICT())
}

// nextWeeklyResetICT is the free-token boundary: Monday 00:00 ICT. Free
// tokens earned by daily check-in stay usable for the current week and reset
// to zero at this boundary; paid grants are never touched.
func nextWeeklyResetICT(now time.Time) time.Time {
	local := now.In(ICT())
	days := (8 - int(local.Weekday())) % 7
	if days == 0 {
		days = 7
	}
	return time.Date(local.Year(), local.Month(), local.Day()+days, 0, 0, 0, 0, ICT())
}

func dailyCheckinDate(now time.Time) string {
	return now.In(ICT()).Format("2006-01-02")
}

func dailyCheckinSourceKey(userID, date string) string {
	return dailyCheckinPrefix + userID + ":" + date
}

func billingNow() time.Time { return time.Now().UTC() }

// EnsureBillingAccount creates the Free account lazily so existing installs do
// not need a data migration before the first request.
func (db *DB) EnsureBillingAccount(userID string) (Row, error) {
	user, err := db.GetUserRaw(userID)
	if err != nil {
		return nil, err
	}
	if user == nil || asString(user["deleted_at"]) != "" {
		return nil, ErrBillingUserMissing
	}
	row, err := db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		plan := "free"
		if asString(user["role"]) == "admin" {
			plan = "enterprise"
		}
		now := billingNow()
		reset := nextMidnightICT(now).UTC().Format(jsonx.TimeFormat)
		weekReset := nextWeeklyResetICT(now).UTC().Format(jsonx.TimeFormat)
		if _, err := db.Exec("INSERT OR IGNORE INTO billing_accounts "+
			"(user_id, plan, plan_status, free_tokens, free_reset_at, free_week_reset_at, paid_tokens, created_at, updated_at) "+
			"VALUES (?, ?, 'active', ?, ?, ?, 0, ?, ?)",
			userID, plan, InitialFreeTokens, reset, weekReset, now.Format(jsonx.TimeFormat), now.Format(jsonx.TimeFormat)); err != nil {
			return nil, err
		}
		row, err = db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
		if err != nil {
			return nil, err
		}
	}
	if row == nil {
		return nil, ErrBillingUserMissing
	}
	return db.refreshFreeBucket(userID, row, billingNow())
}

func (db *DB) refreshFreeBucket(userID string, row Row, now time.Time) (Row, error) {
	plan := strings.ToLower(defaultString(row, "plan", "free"))
	// A 30-day plan is a pass, not a permanent entitlement. Downgrade lazily
	// on read so every caller (limits, check-in, weekly reset, bot quota) sees
	// the free bucket again once the pass ends. Paid tokens are never touched.
	if plan != "free" {
		status := strings.ToLower(defaultString(row, "plan_status", "active"))
		expired := status == "expired"
		if expires, ok := ParseTime(asString(row["plan_expires_at"])); ok && now.After(expires) {
			expired = true
		}
		if expired {
			if _, err := db.Exec("UPDATE billing_accounts SET plan = 'free', plan_status = 'expired', "+
				"catalog_tier = '', free_tokens = 0, free_week_reset_at = ?, updated_at = ? WHERE user_id = ?",
				nextWeeklyResetICT(now).UTC().Format(jsonx.TimeFormat), now.Format(jsonx.TimeFormat), userID); err != nil {
				return nil, err
			}
			next, err := db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
			if err != nil {
				return nil, err
			}
			if next == nil {
				return nil, ErrBillingUserMissing
			}
			row = next
			plan = "free"
		}
	}
	// Free credits are earned with the daily check-in and expire at the next
	// Monday 00:00 ICT. Paid plans do not receive free credits at all; zero any
	// balance left from an earlier free-plan period so only granted paid tokens
	// remain.
	if plan != "free" {
		if asFloat(row["free_tokens"]) == 0 {
			return row, nil
		}
		if _, err := db.Exec("UPDATE billing_accounts SET free_tokens = 0, updated_at = ? WHERE user_id = ?",
			now.Format(jsonx.TimeFormat), userID); err != nil {
			return nil, err
		}
		return db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
	}
	// Fast path: the weekly boundary is still in the future, so no lock or
	// transaction is needed on the many read paths that call this.
	if boundary, ok := ParseTime(asString(row["free_week_reset_at"])); ok && now.Before(boundary) {
		return row, nil
	}
	return db.resetWeeklyFreeTokens(userID, now)
}

// resetWeeklyFreeTokens zeroes the free bucket once the weekly boundary has
// passed. The ledger keeps an entry for each reset so the admin history can
// explain why a balance dropped. Paid tokens are never reset.
func (db *DB) resetWeeklyFreeTokens(userID string, now time.Time) (Row, error) {
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var free, paid float64
	var resetAt string
	if err := tx.QueryRow("SELECT free_tokens, paid_tokens, free_week_reset_at FROM billing_accounts WHERE user_id = ?", userID).
		Scan(&free, &paid, &resetAt); err != nil {
		return nil, err
	}
	boundary, ok := ParseTime(resetAt)
	if !ok {
		next := nextWeeklyResetICT(now).UTC().Format(jsonx.TimeFormat)
		if _, err := tx.Exec("UPDATE billing_accounts SET free_week_reset_at = ?, updated_at = ? WHERE user_id = ?",
			next, now.Format(jsonx.TimeFormat), userID); err != nil {
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
	}
	if now.Before(boundary) {
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
	}
	next := nextWeeklyResetICT(now).UTC().Format(jsonx.TimeFormat)
	free = roundToken(free)
	paid = roundToken(paid)
	if free > 0 {
		sourceKey := "weekly_reset:" + userID + ":" + boundary.UTC().Format(jsonx.TimeFormat)
		if _, err := tx.Exec("INSERT OR IGNORE INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, created_at) "+
			"VALUES (?, ?, ?, ?, 'weekly_reset', ?, 'Làm mới token miễn phí hằng tuần', ?)",
			jsonx.NewID("tl"), userID, -free, paid, sourceKey, now.Format(jsonx.TimeFormat)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec("UPDATE billing_accounts SET free_tokens = 0, free_week_reset_at = ?, updated_at = ? WHERE user_id = ?",
		next, now.Format(jsonx.TimeFormat), userID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return db.QueryOne("SELECT * FROM billing_accounts WHERE user_id = ?", userID)
}

func (db *DB) PlanForUser(userID string) (string, string, PlanLimits, error) {
	user, err := db.GetUserRaw(userID)
	if err != nil {
		return "", "", PlanLimits{}, err
	}
	if user == nil || asString(user["deleted_at"]) != "" {
		return "", "", PlanLimits{}, ErrBillingUserMissing
	}
	acct, err := db.EnsureBillingAccount(userID)
	if err != nil {
		return "", "", PlanLimits{}, err
	}
	plan := strings.ToLower(defaultString(acct, "plan", "free"))
	status := defaultString(acct, "plan_status", "active")
	if expires, ok := ParseTime(asString(acct["plan_expires_at"])); ok && billingNow().After(expires) {
		status = "expired"
	}
	limits := PlanLimitsFor(plan)
	// A 30-day plan stops granting capacity when it expires even though the
	// account keeps the old plan name for display and history.
	if status == "expired" {
		limits = PlanLimitsFor("free")
	}
	if asString(user["role"]) == "admin" {
		limits = UnlimitedPlanLimits()
	} else {
		applyCatalogTier(&limits, asString(acct["catalog_tier"]))
	}
	return plan, status, limits, nil
}

// AISuiteEntitled reports whether the owner's current plan unlocks the AI
// suite. Free plans (AISuiteBots == 0) and expired plans do not; paid and
// grace/trialing plans do. A missing owner or lookup error keeps the legacy
// behaviour (entitled) so unowned/test bots keep working.
func (db *DB) AISuiteEntitled(ownerID string) bool {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return true
	}
	_, status, limits, err := db.PlanForUser(ownerID)
	if err != nil {
		return true
	}
	if status != "" && status != "active" && status != "grace" && status != "trialing" {
		return false
	}
	return limits.AISuiteBots != 0
}

// BotOwnerLimits resolves the plan caps that apply to a bot. Bots without an
// owner are legacy/admin-managed rows, so they keep unlimited catalogue caps.
func (db *DB) BotOwnerLimits(botID string) (PlanLimits, error) {
	bot, err := db.GetBotRaw(botID)
	if err != nil {
		return PlanLimits{}, err
	}
	if bot == nil {
		return PlanLimits{}, ErrNotFound
	}
	ownerID := asString(bot["owner_id"])
	if ownerID == "" {
		return UnlimitedPlanLimits(), nil
	}
	_, _, limits, err := db.PlanForUser(ownerID)
	if err != nil {
		if errors.Is(err, ErrBillingUserMissing) {
			return PlanLimitsFor("free"), nil
		}
		return PlanLimits{}, err
	}
	return limits, nil
}

// LicenseForUser is the single read model used by the admin drawer and the
// owner-facing license page. It never exposes password material.
func (db *DB) LicenseForUser(userID string) (Row, error) {
	user, err := db.GetUser(userID)
	if err != nil {
		return nil, err
	}
	if user == nil || asString(user["deleted_at"]) != "" {
		return nil, ErrBillingUserMissing
	}
	acct, err := db.EnsureBillingAccount(userID)
	if err != nil {
		return nil, err
	}
	plan, status, limits, err := db.PlanForUser(userID)
	if err != nil {
		return nil, err
	}
	active, err := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ? AND slot_state = 'active'", userID)
	if err != nil {
		return nil, err
	}
	locked, err := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ? AND slot_state = 'locked'", userID)
	if err != nil {
		return nil, err
	}
	total, err := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ?", userID)
	if err != nil {
		return nil, err
	}
	aiUsed, err := db.Count("SELECT COUNT(*) AS c FROM bots WHERE owner_id = ? AND deleted_at IS NULL AND ai_suite_enabled = 1", userID)
	if err != nil {
		return nil, err
	}
	free := asFloat(acct["free_tokens"])
	paid := asFloat(acct["paid_tokens"])
	now := billingNow()
	checkinEnabled := plan == "free" && asString(user["role"]) != "admin"
	checkinDate := dailyCheckinDate(now)
	checkinClaimed := false
	if checkinEnabled {
		var existing int
		err := db.QueryRow("SELECT 1 FROM token_ledger WHERE source_key = ?",
			dailyCheckinSourceKey(userID, checkinDate)).Scan(&existing)
		if err == nil {
			checkinClaimed = true
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}
	checkinReason := ""
	if !checkinEnabled {
		if asString(user["role"]) == "admin" {
			checkinReason = "admin"
		} else {
			checkinReason = "paid_plan"
		}
	} else if checkinClaimed {
		checkinReason = "claimed_today"
	}
	checkinNext := nextMidnightICT(now).UTC().Format(jsonx.TimeFormat)
	var freeReset any
	if plan == "free" {
		resetText := asString(acct["free_week_reset_at"])
		if parsed, ok := ParseTime(resetText); ok {
			freeReset = parsed.UTC().Format(jsonx.TimeFormat)
		} else {
			freeReset = nextWeeklyResetICT(now).UTC().Format(jsonx.TimeFormat)
		}
	}
	bots, err := db.BotQuotaSnapshot(userID)
	if err != nil {
		return nil, err
	}
	security, err := db.ManualSendSecurity(userID, now)
	if err != nil {
		return nil, err
	}
	newToday, err := db.NewCustomersToday(userID, now)
	if err != nil {
		return nil, err
	}
	dailyLimit := limits.NewCustomersPerDay
	if asString(user["role"]) == "admin" {
		dailyLimit = -1
	}
	remaining := -1
	over := false
	if dailyLimit >= 0 {
		remaining = dailyLimit - newToday
		if remaining < 0 {
			remaining = 0
		}
		over = newToday > dailyLimit
	}
	return Row{
		"user_id":         userID,
		"username":        asString(user["username"]),
		"plan":            plan,
		"plan_status":     status,
		"plan_started_at": nullString(acct, "plan_started_at"),
		"plan_expires_at": nullString(acct, "plan_expires_at"),
		"catalog_tier":    asString(acct["catalog_tier"]),
		"unlimited":       asString(user["role"]) == "admin",
		"limits": map[string]any{
			"max_bots":               limits.MaxBots,
			"max_active_customers":   limits.MaxActiveCustomers,
			"max_total_customers":    limits.MaxTotalCustomers,
			"ai_suite_bots":          limits.AISuiteBots,
			"ai_lanes":               limits.AILanes,
			"new_customers_per_day":  dailyLimit,
			"max_products":           limits.MaxProducts,
			"max_addons":             limits.MaxAddons,
			"max_addons_per_product": limits.MaxAddonsPerProduct,
		},
		"new_customers_today": map[string]any{
			"date":      now.In(ICT()).Format("2006-01-02"),
			"used":      newToday,
			"limit":     dailyLimit,
			"remaining": remaining,
			"over":      over,
		},
		"tokens": map[string]any{
			"free_remaining": roundToken(free),
			"paid_balance":   roundToken(paid),
			"total":          roundToken(free + paid),
			"free_disabled":  plan != "free",
			"reset_at":       freeReset,
			"week_reset_at":  freeReset,
		},
		"daily_checkin": map[string]any{
			"enabled":       checkinEnabled,
			"available":     checkinEnabled && !checkinClaimed,
			"claimed_today": checkinClaimed,
			"amount":        DailyCheckinAmount,
			"date":          checkinDate,
			"next_at":       checkinNext,
			"reason":        checkinReason,
		},
		"customers": map[string]any{
			"active":      active,
			"locked":      locked,
			"total":       total,
			"limit":       limits.MaxActiveCustomers,
			"total_limit": limits.MaxTotalCustomers,
		},
		"ai_suite": map[string]any{"used": aiUsed, "limit": limits.AISuiteBots},
		"bots":     bots,
		"security": security,
	}, nil
}

// NewCustomersToday counts first-time contacts created during the current
// calendar day in Vietnam. A customer row is inserted only once, on the first
// inbound message, so this naturally counts new customers rather than every
// conversation or returning customer.
func (db *DB) NewCustomersToday(ownerID string, now time.Time) (int, error) {
	local := now.In(ICT())
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, ICT())
	end := start.AddDate(0, 0, 1)
	return db.Count(
		"SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ? AND created_at >= ? AND created_at < ?",
		ownerID,
		start.UTC().Format(jsonx.TimeFormat),
		end.UTC().Format(jsonx.TimeFormat),
	)
}

type TokenConsumption struct {
	Free    bool
	Already bool
	Balance float64
	Cost    float64
}

func roundToken(value float64) float64 {
	return math.Round(value*1000) / 1000
}

// ConsumeAIToken keeps the original one-token reply price for existing callers.
func (db *DB) ConsumeAIToken(userID, sourceKey string) (TokenConsumption, error) {
	return db.ConsumeTokens(userID, sourceKey, 1, "ai_reply")
}

// ConsumeTokens deducts a fractional token amount for a successful AI action.
// The unique source_key makes retries idempotent. Free tokens are used before
// paid tokens. There is deliberately no refund after dispatch.
func (db *DB) ConsumeTokens(userID, sourceKey string, cost float64, reason string) (TokenConsumption, error) {
	if strings.TrimSpace(userID) == "" {
		return TokenConsumption{}, ErrBillingUserMissing
	}
	cost = roundToken(cost)
	if math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
		return TokenConsumption{}, errors.New("invalid token cost")
	}
	if cost <= 0 {
		balance, err := db.TokenBalance(userID)
		return TokenConsumption{Balance: balance}, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = "ai_action"
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return TokenConsumption{}, err
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return TokenConsumption{}, err
	}
	defer tx.Rollback()
	if sourceKey != "" {
		var existing int
		err := tx.QueryRow("SELECT 1 FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing)
		if err == nil {
			return TokenConsumption{Already: true, Balance: db.balanceTx(tx, userID)}, nil
		}
		if err != sql.ErrNoRows {
			return TokenConsumption{}, err
		}
	}
	var free, paid float64
	if err := tx.QueryRow("SELECT free_tokens, paid_tokens FROM billing_accounts WHERE user_id = ?", userID).
		Scan(&free, &paid); err != nil {
		return TokenConsumption{}, err
	}
	free = roundToken(free)
	paid = roundToken(paid)
	if free+paid+0.0005 < cost {
		return TokenConsumption{}, ErrInsufficientTokens
	}
	freeUse := math.Min(free, cost)
	paidUse := roundToken(cost - freeUse)
	freeAfter := roundToken(free - freeUse)
	paidAfter := roundToken(paid - paidUse)
	if freeAfter < 0 {
		freeAfter = 0
	}
	if paidAfter < 0 {
		paidAfter = 0
	}
	if _, err := tx.Exec("UPDATE billing_accounts SET free_tokens = ?, paid_tokens = ?, updated_at = ? WHERE user_id = ?",
		freeAfter, paidAfter, billingNow().Format(jsonx.TimeFormat), userID); err != nil {
		return TokenConsumption{}, err
	}
	balance := roundToken(freeAfter + paidAfter)
	now := billingNow().Format(jsonx.TimeFormat)
	if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, '', ?)",
		jsonx.NewID("tl"), userID, -cost, balance, reason, nullableValue(sourceKey), now); err != nil {
		// A concurrent retry may have inserted the same source_key first.
		if sourceKey != "" {
			var existing int
			if checkErr := tx.QueryRow("SELECT 1 FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing); checkErr == nil {
				_ = tx.Rollback()
				balance, _ := db.TokenBalance(userID)
				return TokenConsumption{Already: true, Balance: balance}, nil
			}
		}
		return TokenConsumption{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenConsumption{}, err
	}
	return TokenConsumption{Free: freeUse > 0, Balance: balance, Cost: cost}, nil
}

func (db *DB) balanceTx(tx *sql.Tx, userID string) float64 {
	var free, paid float64
	_ = tx.QueryRow("SELECT free_tokens, paid_tokens FROM billing_accounts WHERE user_id = ?", userID).Scan(&free, &paid)
	return roundToken(free + paid)
}

func (db *DB) TokenBalance(userID string) (float64, error) {
	acct, err := db.EnsureBillingAccount(userID)
	if err != nil {
		return 0, err
	}
	return roundToken(asFloat(acct["free_tokens"]) + asFloat(acct["paid_tokens"])), nil
}

// DailyCheckinResult is intentionally small: the handler only needs to tell the
// browser whether this was a fresh claim, how much was added and the new
// balance. The date and next reset come from the server clock, never the client.
type DailyCheckinResult struct {
	Claimed bool
	Already bool
	Amount  float64
	Balance float64
	Date    string
	NextAt  string
}

// ClaimDailyCheckin grants exactly 10 free credits once per ICT calendar day.
// The unique token_ledger.source_key is the source of truth, so refreshing the
// page, opening a second tab, or replaying the request cannot grant a second
// batch. Paid plans are rejected before any write.
func (db *DB) ClaimDailyCheckin(userID string, now time.Time) (DailyCheckinResult, error) {
	if now.IsZero() {
		now = billingNow()
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return DailyCheckinResult{}, err
	}
	date := dailyCheckinDate(now)
	sourceKey := dailyCheckinSourceKey(userID, date)
	nextAt := nextMidnightICT(now).UTC().Format(jsonx.TimeFormat)
	result := DailyCheckinResult{Amount: DailyCheckinAmount, Date: date, NextAt: nextAt}

	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return DailyCheckinResult{}, err
	}
	defer tx.Rollback()

	var plan string
	var free, paid float64
	if err := tx.QueryRow("SELECT plan, free_tokens, paid_tokens FROM billing_accounts WHERE user_id = ?", userID).
		Scan(&plan, &free, &paid); err != nil {
		return DailyCheckinResult{}, err
	}
	if strings.ToLower(strings.TrimSpace(plan)) != "free" {
		return DailyCheckinResult{}, ErrDailyCheckinPaidPlan
	}

	var existing int
	err = tx.QueryRow("SELECT 1 FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing)
	if err == nil {
		result.Already = true
		result.Balance = roundToken(free + paid)
		return result, nil
	}
	if err != sql.ErrNoRows {
		return DailyCheckinResult{}, err
	}

	freeAfter := roundToken(free + DailyCheckinAmount)
	balance := roundToken(freeAfter + paid)
	if _, err := tx.Exec("UPDATE billing_accounts SET free_tokens = ?, free_reset_at = ?, updated_at = ? WHERE user_id = ?",
		freeAfter, nextAt, now.Format(jsonx.TimeFormat), userID); err != nil {
		return DailyCheckinResult{}, err
	}
	if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		jsonx.NewID("tl"), userID, DailyCheckinAmount, balance, dailyCheckinReason, sourceKey,
		"Điểm danh ngày "+date, now.Format(jsonx.TimeFormat)); err != nil {
		// A concurrent request may have inserted the same daily key first.
		var raced int
		if checkErr := tx.QueryRow("SELECT 1 FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&raced); checkErr == nil {
			_ = tx.Rollback()
			current, balanceErr := db.TokenBalance(userID)
			if balanceErr != nil {
				return DailyCheckinResult{}, balanceErr
			}
			result.Already = true
			result.Balance = current
			return result, nil
		}
		return DailyCheckinResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DailyCheckinResult{}, err
	}
	result.Claimed = true
	result.Balance = balance
	return result, nil
}

// GrantTokens adds paid tokens. It never changes the plan or customer limits.
func (db *DB) GrantTokens(userID string, units int, reason, note, expiresAt, actorID, sourceKey string) (Row, error) {
	if units <= 0 || units > 100000000 {
		return nil, fmt.Errorf("invalid token grant")
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return nil, err
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if sourceKey != "" {
		var existing string
		if err := tx.QueryRow("SELECT id FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing); err == nil {
			return db.tokenLedgerRow(db, existing)
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}
	now := billingNow().Format(jsonx.TimeFormat)
	grantID := jsonx.NewID("gr")
	if _, err := tx.Exec("INSERT INTO billing_grants (id, user_id, kind, units, reason, note, expires_at, created_by, created_at) "+
		"VALUES (?, ?, 'tokens', ?, ?, ?, ?, ?, ?)",
		grantID, userID, units, reason, note, nullableValue(expiresAt), actorID, now); err != nil {
		return nil, err
	}
	if _, err := tx.Exec("UPDATE billing_accounts SET paid_tokens = paid_tokens + ?, updated_at = ? WHERE user_id = ?",
		units, now, userID); err != nil {
		return nil, err
	}
	balance := db.balanceTx(tx, userID)
	ledgerID := jsonx.NewID("tl")
	if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, actor_id, created_at) "+
		"VALUES (?, ?, ?, ?, 'grant', ?, ?, ?, ?)",
		ledgerID, userID, units, balance, nullableValue(sourceKey), note, actorID, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return Row{"grant_id": grantID, "ledger_id": ledgerID, "balance": balance, "units": units}, nil
}

// PlanPurchaseResult is the read model returned after paying for a 30-day
// plan with paid tokens. TokensSpent is zero on an idempotent replay.
type PlanPurchaseResult struct {
	Plan        string  `json:"plan"`
	ExpiresAt   string  `json:"expires_at"`
	TokensSpent float64 `json:"tokens_spent"`
	Balance     float64 `json:"balance"`
	Already     bool    `json:"already"`
}

// BotSlotPurchaseResult is the read model returned after paying for extra bot
// slots with paid tokens.
type BotSlotPurchaseResult struct {
	Quantity    int     `json:"quantity"`
	ExpiresAt   string  `json:"expires_at"`
	TokensSpent float64 `json:"tokens_spent"`
	Balance     float64 `json:"balance"`
	Already     bool    `json:"already"`
}

// PurchasePlan spends paid tokens on a 30-day plan. Free tokens are never
// accepted because they reset weekly and would let a free account farm plan
// capacity. An active plan can be extended or upgraded; a cheaper plan is
// rejected until the current one expires.
func (db *DB) PurchasePlan(userID, plan, sourceKey string) (PlanPurchaseResult, error) {
	plan = strings.ToLower(strings.TrimSpace(plan))
	price := PlanTokenPrice(plan)
	if price == 0 {
		return PlanPurchaseResult{}, ErrPlanInvalid
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return PlanPurchaseResult{}, err
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return PlanPurchaseResult{}, err
	}
	defer tx.Rollback()
	var currentPlan, status, expiresAt string
	var free, paid float64
	if err := tx.QueryRow("SELECT plan, plan_status, COALESCE(plan_expires_at, ''), free_tokens, paid_tokens "+
		"FROM billing_accounts WHERE user_id = ?", userID).
		Scan(&currentPlan, &status, &expiresAt, &free, &paid); err != nil {
		return PlanPurchaseResult{}, err
	}
	if sourceKey != "" {
		var existing string
		if err := tx.QueryRow("SELECT id FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing); err == nil {
			return PlanPurchaseResult{
				Plan: currentPlan, ExpiresAt: expiresAt, Balance: roundToken(free + paid), Already: true,
			}, nil
		} else if err != sql.ErrNoRows {
			return PlanPurchaseResult{}, err
		}
	}
	now := billingNow()
	currentExpiry, hasExpiry := ParseTime(expiresAt)
	active := status == "active" || status == "grace" || status == "trialing"
	if hasExpiry && now.After(currentExpiry) {
		active = false
	}
	currentPlan = strings.ToLower(strings.TrimSpace(currentPlan))
	if active && currentPlan != "free" && PlanRank(currentPlan) > PlanRank(plan) {
		return PlanPurchaseResult{}, ErrPlanDowngradeBlocked
	}
	paid = roundToken(paid)
	if paid+0.0005 < float64(price) {
		return PlanPurchaseResult{}, ErrInsufficientPaidTokens
	}
	base := now
	if hasExpiry && currentExpiry.After(now) {
		base = currentExpiry
	}
	newExpiry := base.AddDate(0, 0, PlanDurationDays).UTC().Format(jsonx.TimeFormat)
	newPaid := roundToken(paid - float64(price))
	if _, err := tx.Exec("UPDATE billing_accounts SET plan = ?, plan_status = 'active', "+
		"plan_started_at = COALESCE(plan_started_at, ?), plan_expires_at = ?, paid_tokens = ?, free_tokens = 0, "+
		"updated_at = ? WHERE user_id = ?",
		plan, now.Format(jsonx.TimeFormat), newExpiry, newPaid, now.Format(jsonx.TimeFormat), userID); err != nil {
		return PlanPurchaseResult{}, err
	}
	balance := db.balanceTx(tx, userID)
	if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		jsonx.NewID("tl"), userID, -float64(price), balance, planPurchaseReason,
		nullableValue(sourceKey), "Mua gói "+plan+" 30 ngày", now.Format(jsonx.TimeFormat)); err != nil {
		return PlanPurchaseResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PlanPurchaseResult{}, err
	}
	return PlanPurchaseResult{
		Plan: plan, ExpiresAt: newExpiry, TokensSpent: float64(price), Balance: balance,
	}, nil
}

// PurchaseBotSlots spends paid tokens on extra bot slots that stay active for
// 30 days. Slots are additive rows so repeated purchases stack instead of
// overwriting an admin-granted bot limit.
func (db *DB) PurchaseBotSlots(userID string, quantity int, sourceKey string) (BotSlotPurchaseResult, error) {
	if quantity < 1 || quantity > MaxBotSlotsPerPurchase {
		return BotSlotPurchaseResult{}, ErrBotSlotsInvalid
	}
	price := quantity * ExtraBotSlotTokens
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return BotSlotPurchaseResult{}, err
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return BotSlotPurchaseResult{}, err
	}
	defer tx.Rollback()
	var free, paid float64
	if err := tx.QueryRow("SELECT free_tokens, paid_tokens FROM billing_accounts WHERE user_id = ?", userID).
		Scan(&free, &paid); err != nil {
		return BotSlotPurchaseResult{}, err
	}
	if sourceKey != "" {
		var existing string
		if err := tx.QueryRow("SELECT id FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing); err == nil {
			return BotSlotPurchaseResult{
				Quantity: quantity, Balance: roundToken(free + paid), Already: true,
			}, nil
		} else if err != sql.ErrNoRows {
			return BotSlotPurchaseResult{}, err
		}
	}
	paid = roundToken(paid)
	if paid+0.0005 < float64(price) {
		return BotSlotPurchaseResult{}, ErrInsufficientPaidTokens
	}
	now := billingNow()
	expiresAt := now.AddDate(0, 0, ExtraBotSlotDays).UTC().Format(jsonx.TimeFormat)
	newPaid := roundToken(paid - float64(price))
	if _, err := tx.Exec("UPDATE billing_accounts SET paid_tokens = ?, updated_at = ? WHERE user_id = ?",
		newPaid, now.Format(jsonx.TimeFormat), userID); err != nil {
		return BotSlotPurchaseResult{}, err
	}
	if _, err := tx.Exec("INSERT INTO bot_slots (id, user_id, quantity, expires_at, source_key, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?)",
		jsonx.NewID("bs"), userID, quantity, expiresAt, nullableValue(sourceKey),
		now.Format(jsonx.TimeFormat)); err != nil {
		return BotSlotPurchaseResult{}, err
	}
	balance := db.balanceTx(tx, userID)
	if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, created_at) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		jsonx.NewID("tl"), userID, -float64(price), balance, botSlotPurchaseReason,
		nullableValue(sourceKey), fmt.Sprintf("Mua %d slot bot 30 ngày", quantity),
		now.Format(jsonx.TimeFormat)); err != nil {
		return BotSlotPurchaseResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return BotSlotPurchaseResult{}, err
	}
	return BotSlotPurchaseResult{
		Quantity: quantity, ExpiresAt: expiresAt, TokensSpent: float64(price), Balance: balance,
	}, nil
}

// ActiveBotSlots returns the number of purchased slots that have not expired.
func (db *DB) ActiveBotSlots(userID string) (int, error) {
	if strings.TrimSpace(userID) == "" {
		return 0, nil
	}
	return db.Count(
		"SELECT COALESCE(SUM(quantity), 0) AS c FROM bot_slots WHERE user_id = ? AND expires_at > ?",
		userID, billingNow().Format(jsonx.TimeFormat),
	)
}

// AdjustTokens is the admin correction path. A positive delta adds paid
// tokens; a negative delta drains paid tokens first, then free tokens, and
// clamps at zero so "clear all" is always safe. The ledger records the actual
// applied amount, while the requested amount is returned for the UI.
func (db *DB) AdjustTokens(userID string, delta float64, reason, note, actorID, sourceKey string) (Row, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, ErrBillingUserMissing
	}
	delta = roundToken(delta)
	if math.IsNaN(delta) || math.IsInf(delta, 0) || delta == 0 || math.Abs(delta) > 100000000 {
		return nil, fmt.Errorf("invalid token adjustment")
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = "admin_adjust"
	}
	db.billingMu.Lock()
	defer db.billingMu.Unlock()
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if sourceKey != "" {
		var existing string
		if err := tx.QueryRow("SELECT id FROM token_ledger WHERE source_key = ?", sourceKey).Scan(&existing); err == nil {
			return db.tokenLedgerRow(tx, existing)
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}
	var free, paid float64
	if err := tx.QueryRow("SELECT free_tokens, paid_tokens FROM billing_accounts WHERE user_id = ?", userID).
		Scan(&free, &paid); err != nil {
		return nil, err
	}
	free = roundToken(free)
	paid = roundToken(paid)
	applied := delta
	if delta > 0 {
		paid = roundToken(paid + delta)
	} else {
		remaining := -delta
		paidUse := math.Min(paid, remaining)
		paid = roundToken(paid - paidUse)
		remaining = roundToken(remaining - paidUse)
		freeUse := math.Min(free, remaining)
		free = roundToken(free - freeUse)
		applied = roundToken(-(paidUse + freeUse))
	}
	balance := roundToken(free + paid)
	if applied != 0 {
		now := billingNow().Format(jsonx.TimeFormat)
		if _, err := tx.Exec("UPDATE billing_accounts SET free_tokens = ?, paid_tokens = ?, updated_at = ? WHERE user_id = ?",
			free, paid, now, userID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec("INSERT INTO token_ledger (id, user_id, delta, balance_after, reason, source_key, note, actor_id, created_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			jsonx.NewID("tl"), userID, applied, balance, reason, nullableValue(sourceKey), note, actorID, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return Row{
		"balance": balance, "delta": applied, "requested": delta,
		"free_remaining": free, "paid_balance": paid,
	}, nil
}

func (db *DB) tokenLedgerRow(q interface {
	QueryRow(string, ...any) *sql.Row
}, ledgerID string) (Row, error) {
	var id, userID, reason, note, createdAt string
	var delta, balance float64
	if err := q.QueryRow("SELECT id, user_id, delta, balance_after, reason, note, created_at FROM token_ledger WHERE id = ?", ledgerID).
		Scan(&id, &userID, &delta, &balance, &reason, &note, &createdAt); err != nil {
		return nil, err
	}
	return Row{"ledger_id": id, "user_id": userID, "delta": roundToken(delta), "balance": roundToken(balance), "reason": reason, "note": note, "created_at": createdAt}, nil
}

func (db *DB) ListTokenLedger(userID string, limit int) ([]Row, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := db.Query("SELECT * FROM token_ledger WHERE user_id = ? ORDER BY created_at DESC, rowid DESC LIMIT ?", userID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Row, 0, len(rows))
	for _, row := range rows {
		out = append(out, Row{
			"id": row["id"], "delta": roundToken(asFloat(row["delta"])), "balance_after": roundToken(asFloat(row["balance_after"])),
			"reason": row["reason"], "note": nullString(row, "note"), "created_at": row["created_at"],
		})
	}
	return out, nil
}

// SetPlan is an admin operation. Upgrading to a paid plan disables the free
// token bucket and daily check-in for that account; granted paid tokens are preserved.
func (db *DB) SetPlan(userID, plan, status, expiresAt string) error {
	plan = strings.ToLower(strings.TrimSpace(plan))
	if !map[string]bool{"free": true, "starter": true, "growth": true, "enterprise": true}[plan] {
		return fmt.Errorf("invalid plan")
	}
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "grace" && status != "expired" {
		return fmt.Errorf("invalid plan status")
	}
	if _, err := db.EnsureBillingAccount(userID); err != nil {
		return err
	}
	now := billingNow().Format(jsonx.TimeFormat)
	_, err := db.Exec("UPDATE billing_accounts SET plan = ?, plan_status = ?, plan_started_at = COALESCE(plan_started_at, ?), "+
		"plan_expires_at = ?, free_tokens = CASE WHEN ? = 'free' THEN free_tokens ELSE 0 END, updated_at = ? "+
		"WHERE user_id = ?",
		plan, status, now, nullableValue(expiresAt), plan, now, userID)
	return err
}

// --- customer slots -------------------------------------------------------

// TouchCustomer promotes the contact and locks the oldest active contact when
// the plan's active-slot cap is exceeded. It is safe to call inside a larger
// intake transaction.
func (db *DB) TouchCustomer(ownerID, platform, contactID string) (string, error) {
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	state, err := db.TouchCustomerTx(tx, ownerID, platform, contactID, billingNow())
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return state, nil
}

func (db *DB) TouchCustomerTx(tx *sql.Tx, ownerID, platform, contactID string, now time.Time) (string, error) {
	if ownerID == "" || platform == "" || contactID == "" {
		return "", nil
	}
	var role string
	if err := tx.QueryRow("SELECT role FROM users WHERE id = ? AND deleted_at IS NULL", ownerID).Scan(&role); err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	limits := PlanLimitsFor("free")
	var plan string
	if err := tx.QueryRow("SELECT plan FROM billing_accounts WHERE user_id = ?", ownerID).Scan(&plan); err == nil {
		limits = PlanLimitsFor(plan)
	} else if err != sql.ErrNoRows {
		return "", err
	}
	if role == "admin" {
		limits.MaxActiveCustomers = -1
		limits.MaxTotalCustomers = -1
		limits.NewCustomersPerDay = -1
	}
	nowText := now.UTC().Format(jsonx.TimeFormat)
	var state string
	err := tx.QueryRow("SELECT slot_state FROM billing_customers WHERE owner_id = ? AND platform = ? AND contact_id = ?",
		ownerID, platform, contactID).Scan(&state)
	if err == sql.ErrNoRows {
		if limits.MaxTotalCustomers >= 0 {
			var total int
			if err := tx.QueryRow("SELECT COUNT(*) FROM billing_customers WHERE owner_id = ?", ownerID).Scan(&total); err != nil {
				return "", err
			}
			if total >= limits.MaxTotalCustomers {
				return "blocked_total", nil
			}
		}
		state = "active"
		if _, err := tx.Exec("INSERT INTO billing_customers "+
			"(owner_id, platform, contact_id, slot_state, last_activity_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'active', ?, ?, ?)",
			ownerID, platform, contactID, nowText, nowText, nowText); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	} else {
		newState := "active"
		if _, err := tx.Exec("UPDATE billing_customers SET slot_state = ?, last_activity_at = ?, "+
			"locked_at = CASE WHEN ? = 'active' THEN NULL ELSE locked_at END, updated_at = ? "+
			"WHERE owner_id = ? AND platform = ? AND contact_id = ?",
			newState, nowText, newState, nowText, ownerID, platform, contactID); err != nil {
			return "", err
		}
		state = newState
	}
	if limits.MaxActiveCustomers < 0 {
		return state, nil
	}
	var active int
	if err := tx.QueryRow("SELECT COUNT(*) FROM billing_customers WHERE owner_id = ? AND slot_state = 'active'", ownerID).Scan(&active); err != nil {
		return "", err
	}
	for active > limits.MaxActiveCustomers {
		var victimPlatform, victim string
		if err := tx.QueryRow("SELECT platform, contact_id FROM billing_customers WHERE owner_id = ? AND slot_state = 'active' "+
			"AND NOT (platform = ? AND contact_id = ?) ORDER BY last_activity_at ASC, rowid ASC LIMIT 1",
			ownerID, platform, contactID).Scan(&victimPlatform, &victim); err != nil {
			if err == sql.ErrNoRows {
				break
			}
			return "", err
		}
		if _, err := tx.Exec("UPDATE billing_customers SET slot_state = 'locked', locked_at = ?, updated_at = ? "+
			"WHERE owner_id = ? AND slot_state = 'active' AND platform = ? AND contact_id = ?",
			nowText, nowText, ownerID, victimPlatform, victim); err != nil {
			return "", err
		}
		active--
	}
	return state, nil
}

func (db *DB) CustomerBlocked(ownerID, platform, contactID string) (bool, error) {
	if ownerID == "" || platform == "" || contactID == "" {
		return false, nil
	}
	var role string
	if err := db.QueryRow("SELECT role FROM users WHERE id = ? AND deleted_at IS NULL", ownerID).Scan(&role); err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	if role == "admin" {
		return false, nil
	}
	var exists int
	err := db.QueryRow("SELECT 1 FROM billing_customers WHERE owner_id = ? AND platform = ? AND contact_id = ?",
		ownerID, platform, contactID).Scan(&exists)
	if err == nil {
		return false, nil
	}
	if err != sql.ErrNoRows {
		return false, err
	}
	limits := PlanLimitsFor("free")
	var plan string
	if err := db.QueryRow("SELECT plan FROM billing_accounts WHERE user_id = ?", ownerID).Scan(&plan); err == nil {
		limits = PlanLimitsFor(plan)
	} else if err != sql.ErrNoRows {
		return false, err
	}
	if limits.MaxTotalCustomers < 0 {
		return false, nil
	}
	total, err := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ?", ownerID)
	if err != nil {
		return false, err
	}
	return total >= limits.MaxTotalCustomers, nil
}

func (db *DB) CustomerSlot(ownerID, platform, contactID string) (string, error) {
	var state string
	err := db.QueryRow("SELECT slot_state FROM billing_customers WHERE owner_id = ? AND platform = ? AND contact_id = ?",
		ownerID, platform, contactID).Scan(&state)
	if err == sql.ErrNoRows {
		return "active", nil
	}
	return state, err
}

// MigrateBillingCustomers seeds slot rows from existing conversations once.
// Existing rows are preserved, so this is safe to run on every boot.
func (db *DB) MigrateBillingCustomers() error {
	rows, err := db.Query("SELECT b.owner_id, c.platform, c.contact_id, MAX(COALESCE(c.last_message_at, '')) AS last_at " +
		"FROM conversations c JOIN bots b ON b.id = c.bot_id " +
		"WHERE b.owner_id IS NOT NULL AND b.owner_id <> '' " +
		"GROUP BY b.owner_id, c.platform, c.contact_id")
	if err != nil {
		return err
	}
	owners := map[string]bool{}
	now := billingNow().Format(jsonx.TimeFormat)
	for _, row := range rows {
		ownerID := asString(row["owner_id"])
		platform := asString(row["platform"])
		contactID := asString(row["contact_id"])
		lastAt := asString(row["last_at"])
		if lastAt == "" {
			lastAt = now
		}
		if _, err := db.Exec("INSERT OR IGNORE INTO billing_customers "+
			"(owner_id, platform, contact_id, slot_state, last_activity_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, 'active', ?, ?, ?)",
			ownerID, platform, contactID, lastAt, now, now); err != nil {
			return err
		}
		owners[ownerID] = true
	}
	for ownerID := range owners {
		if err := db.enforceCustomerSlots(ownerID); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) enforceCustomerSlots(ownerID string) error {
	var role string
	if err := db.QueryRow("SELECT role FROM users WHERE id = ? AND deleted_at IS NULL", ownerID).Scan(&role); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	limits := PlanLimitsFor("free")
	var plan string
	if err := db.QueryRow("SELECT plan FROM billing_accounts WHERE user_id = ?", ownerID).Scan(&plan); err == nil {
		limits = PlanLimitsFor(plan)
	} else if err != sql.ErrNoRows {
		return err
	}
	if role == "admin" || limits.MaxActiveCustomers < 0 {
		return nil
	}
	var active int
	if err := db.QueryRow("SELECT COUNT(*) FROM billing_customers WHERE owner_id = ? AND slot_state = 'active'", ownerID).Scan(&active); err != nil {
		return err
	}
	now := billingNow().Format(jsonx.TimeFormat)
	for active > limits.MaxActiveCustomers {
		var platform, contactID string
		if err := db.QueryRow("SELECT platform, contact_id FROM billing_customers WHERE owner_id = ? AND slot_state = 'active' "+
			"ORDER BY last_activity_at ASC, rowid ASC LIMIT 1", ownerID).Scan(&platform, &contactID); err != nil {
			if err == sql.ErrNoRows {
				break
			}
			return err
		}
		if _, err := db.Exec("UPDATE billing_customers SET slot_state = 'locked', locked_at = ?, updated_at = ? "+
			"WHERE owner_id = ? AND platform = ? AND contact_id = ?",
			now, now, ownerID, platform, contactID); err != nil {
			return err
		}
		active--
	}
	return nil
}
