package store

import (
	"sort"
	"strings"
	"time"

	"botcontrolplane/internal/jsonx"
)

// AnalyticsCustomer is one row of the customer table. ConversationID is the
// newest conversation for this contact; the UI uses it to schedule a message.
type AnalyticsCustomer struct {
	Platform        string   `json:"platform"`
	ContactID       string   `json:"contact_id"`
	DisplayName     string   `json:"display_name"`
	Phone           string   `json:"phone"`
	ContactName     string   `json:"contact_name"`
	ConversationID  string   `json:"conversation_id"`
	BotID           string   `json:"bot_id"`
	CreatedAt       string   `json:"created_at"`
	LastActivityAt  string   `json:"last_activity_at"`
	Labels          []string `json:"labels"`
	LabelCodes      []string `json:"label_codes"`
	PurchasedAt     string   `json:"purchased_at"`
	NextBookingAt   string   `json:"next_booking_at"`
	NextBookingDate string   `json:"next_booking_date"`
}

type AnalyticsPoint struct {
	Date      string `json:"date"`
	New       int    `json:"new"`
	Purchased int    `json:"purchased"`
	Bookings  int    `json:"bookings"`
}

type AnalyticsHour struct {
	Hour int `json:"hour"`
	New  int `json:"new"`
}

type AnalyticsPlatform struct {
	Platform  string `json:"platform"`
	New       int    `json:"new"`
	Purchased int    `json:"purchased"`
}

// AnalyticsLabelStat is one label row in the customer breakdown. A customer
// with several labels is counted in each of them.
type AnalyticsLabelStat struct {
	Code           string  `json:"code"`
	Name           string  `json:"name"`
	Customers      int     `json:"customers"`
	Purchased      int     `json:"purchased"`
	ConversionRate float64 `json:"conversion_rate"`
}

type CustomerAnalytics struct {
	From             string               `json:"from"`
	To               string               `json:"to"`
	NewCustomers     int                  `json:"new_customers"`
	PurchasedCount   int                  `json:"purchased_customers"`
	ConversionRate   float64              `json:"conversion_rate"`
	TotalCustomers   int                  `json:"total_customers"`
	BookingsCount    int                  `json:"bookings"`
	Daily            []AnalyticsPoint     `json:"daily"`
	Hours            []AnalyticsHour      `json:"hours"`
	Platforms        []AnalyticsPlatform  `json:"platforms"`
	Customers        []AnalyticsCustomer  `json:"customers"`
	Purchased        []AnalyticsCustomer  `json:"purchased"`
	PurchasedTotal   int                  `json:"purchased_total"`
	Labels           []CustomerLabel      `json:"labels"`
	LabelStats       []AnalyticsLabelStat `json:"label_stats"`
	CustomerLimit    int                  `json:"customer_limit"`
	CustomerHasMore  bool                 `json:"customer_has_more"`
	CustomerFiltered int                  `json:"customer_filtered"`
}

// CustomerAnalytics aggregates the small tables directly. There is no AI call
// and no message-body scan, so adding this page does not add token cost.
func (db *DB) CustomerAnalytics(ownerID string, from, to time.Time, query, platform, label string, limit int) (*CustomerAnalytics, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	fromUTC := from.UTC().Format(jsonx.TimeFormat)
	toUTC := to.UTC().Format(jsonx.TimeFormat)
	local := time.FixedZone("ICT", 7*3600)
	fromLocal := from.In(local)
	toLocal := to.In(local)

	// New customers in the selected range.
	newRows, err := db.Query(
		"SELECT platform, contact_id, created_at, last_activity_at "+
			"FROM billing_customers WHERE owner_id = ? AND created_at >= ? AND created_at < ? "+
			"ORDER BY created_at DESC",
		ownerID, fromUTC, toUTC,
	)
	if err != nil {
		return nil, err
	}

	// Paid customers in the range. All-time purchased rows are loaded below for
	// the "khách đã mua" table.
	purchaseRows, err := db.Query(
		"SELECT platform, contact_id, purchased_at FROM contact_profiles "+
			"WHERE owner_id = ? AND purchased_at IS NOT NULL AND purchased_at <> '' "+
			"AND purchased_at >= ? AND purchased_at < ?",
		ownerID, fromUTC, toUTC,
	)
	if err != nil {
		return nil, err
	}

	profiles, err := db.ownerProfileMap(ownerID)
	if err != nil {
		return nil, err
	}
	bookings, err := db.ownerPendingBookingMap(ownerID)
	if err != nil {
		return nil, err
	}
	conversations, err := db.ownerLatestConversationMap(ownerID)
	if err != nil {
		return nil, err
	}
	labels, err := db.OwnerCustomerLabels(ownerID)
	if err != nil {
		return nil, err
	}

	// Daily buckets. to is exclusive (the handler adds one day to the user's
	// chosen end date), so a 1-day range has exactly one bucket.
	dayCount := int(toLocal.Sub(fromLocal).Hours() / 24)
	if dayCount < 1 {
		dayCount = 1
	}
	if dayCount > 400 {
		dayCount = 400
		toLocal = fromLocal.AddDate(0, 0, dayCount)
		toUTC = toLocal.UTC().Format(jsonx.TimeFormat)
	}
	points := make([]AnalyticsPoint, 0, dayCount)
	dayIndex := map[string]int{}
	for i := 0; i < dayCount; i++ {
		date := fromLocal.AddDate(0, 0, i).Format("2006-01-02")
		dayIndex[date] = len(points)
		points = append(points, AnalyticsPoint{Date: date})
	}

	hours := make([]AnalyticsHour, 24)
	for i := range hours {
		hours[i].Hour = i
	}
	platforms := map[string]*AnalyticsPlatform{}
	platformFor := func(name string) *AnalyticsPlatform {
		item := platforms[name]
		if item == nil {
			item = &AnalyticsPlatform{Platform: name}
			platforms[name] = item
		}
		return item
	}

	purchasedSet := map[string]bool{}
	for _, row := range purchaseRows {
		key := bookingKey(asString(row["platform"]), asString(row["contact_id"]))
		purchasedSet[key] = true
		at, ok := jsonx.ParseTime(asString(row["purchased_at"]))
		if ok {
			date := at.In(local).Format("2006-01-02")
			if index, exists := dayIndex[date]; exists {
				points[index].Purchased++
			}
		}
		platformFor(asString(row["platform"])).Purchased++
	}

	totalCustomers, err := db.Count("SELECT COUNT(*) AS c FROM billing_customers WHERE owner_id = ?", ownerID)
	if err != nil {
		return nil, err
	}

	customers := make([]AnalyticsCustomer, 0, len(newRows))
	for _, row := range newRows {
		contactPlatform := asString(row["platform"])
		contactID := asString(row["contact_id"])
		key := bookingKey(contactPlatform, contactID)
		profile := profiles[key]
		item := analyticsCustomer(contactPlatform, contactID, asString(row["created_at"]),
			asString(row["last_activity_at"]), profile, conversations[key])
		applyAnalyticsLabelNames(&item, labels)
		if booking := bookings[key]; booking != nil {
			item.NextBookingAt = asString(booking["scheduled_at"])
			item.NextBookingDate = asString(booking["scheduled_date"])
		}
		customers = append(customers, item)
		platformFor(contactPlatform).New++
		if created, ok := jsonx.ParseTime(asString(row["created_at"])); ok {
			localAt := created.In(local)
			if index, exists := dayIndex[localAt.Format("2006-01-02")]; exists {
				points[index].New++
			}
			hours[localAt.Hour()].New++
		}
	}

	// Count bookings in the selected local dates.
	bookingRows, err := db.Query(
		"SELECT scheduled_date FROM customer_bookings WHERE owner_id = ? "+
			"AND scheduled_date >= ? AND scheduled_date < ? AND status <> 'cancelled'",
		ownerID, fromLocal.Format("2006-01-02"), toLocal.Format("2006-01-02"),
	)
	if err != nil {
		return nil, err
	}
	for _, row := range bookingRows {
		if index, exists := dayIndex[asString(row["scheduled_date"])]; exists {
			points[index].Bookings++
		}
	}

	// All-time purchased table (not restricted to the KPI range).
	allPurchasedRows, err := db.Query(
		"SELECT platform, contact_id, purchased_at FROM contact_profiles "+
			"WHERE owner_id = ? AND purchased_at IS NOT NULL AND purchased_at <> '' "+
			"ORDER BY purchased_at DESC LIMIT 500",
		ownerID,
	)
	if err != nil {
		return nil, err
	}
	purchased := make([]AnalyticsCustomer, 0, len(allPurchasedRows))
	for _, row := range allPurchasedRows {
		contactPlatform := asString(row["platform"])
		contactID := asString(row["contact_id"])
		key := bookingKey(contactPlatform, contactID)
		profile := profiles[key]
		item := analyticsCustomer(contactPlatform, contactID, "", "", profile, conversations[key])
		applyAnalyticsLabelNames(&item, labels)
		item.PurchasedAt = asString(row["purchased_at"])
		if booking := bookings[key]; booking != nil {
			item.NextBookingAt = asString(booking["scheduled_at"])
			item.NextBookingDate = asString(booking["scheduled_date"])
		}
		purchased = append(purchased, item)
	}

	labelCode := ""
	if strings.TrimSpace(label) != "" {
		if matched, ok := labelCodesMatch(labels, label); ok {
			labelCode = matched
		} else {
			labelCode = "\x00unknown"
		}
	}
	filtered := filterAnalyticsCustomers(customers, query, platform, labelCode)
	totalFiltered := len(filtered)
	hasMore := totalFiltered > limit
	if hasMore {
		filtered = filtered[:limit]
	}

	platformList := make([]AnalyticsPlatform, 0, len(platforms))
	for _, item := range platforms {
		platformList = append(platformList, *item)
	}
	sort.Slice(platformList, func(i, j int) bool { return platformList[i].Platform < platformList[j].Platform })

	conversion := 0.0
	if len(newRows) > 0 {
		conversion = float64(len(purchaseRows)) / float64(len(newRows)) * 100
	}

	return &CustomerAnalytics{
		From:             fromLocal.Format("2006-01-02"),
		To:               toLocal.Format("2006-01-02"),
		NewCustomers:     len(newRows),
		PurchasedCount:   len(purchaseRows),
		ConversionRate:   conversion,
		TotalCustomers:   totalCustomers,
		BookingsCount:    len(bookingRows),
		Daily:            points,
		Hours:            hours,
		Platforms:        platformList,
		Customers:        filtered,
		Purchased:        purchased,
		PurchasedTotal:   len(allPurchasedRows),
		Labels:           labels,
		LabelStats:       labelStats(customers, labels),
		CustomerLimit:    limit,
		CustomerHasMore:  hasMore,
		CustomerFiltered: totalFiltered,
	}, nil
}

func (db *DB) ownerProfileMap(ownerID string) (map[string]Row, error) {
	rows, err := db.Query("SELECT * FROM contact_profiles WHERE owner_id = ?", ownerID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Row, len(rows))
	for _, row := range rows {
		out[bookingKey(asString(row["platform"]), asString(row["contact_id"]))] = row
	}
	return out, nil
}

func (db *DB) ownerPendingBookingMap(ownerID string) (map[string]Row, error) {
	rows, err := db.Query(
		"SELECT b.platform, b.contact_id, b.scheduled_at, b.scheduled_date "+
			"FROM customer_bookings b WHERE b.owner_id = ? AND b.status IN ('pending','sending') "+
			"ORDER BY b.scheduled_at ASC", ownerID,
	)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Row, len(rows))
	for _, row := range rows {
		key := bookingKey(asString(row["platform"]), asString(row["contact_id"]))
		if _, exists := out[key]; !exists {
			out[key] = row
		}
	}
	return out, nil
}

func bookingKey(platform, contactID string) string {
	return platform + "\x00" + contactID
}

func (db *DB) ownerLatestConversationMap(ownerID string) (map[string]Row, error) {
	rows, err := db.Query(
		"SELECT c.platform, c.contact_id, c.id, c.bot_id, c.contact_name, c.last_message_at "+
			"FROM conversations c JOIN bots b ON b.id = c.bot_id "+
			"WHERE b.owner_id = ? AND (b.deleted_at IS NULL OR b.deleted_at = '') "+
			"ORDER BY COALESCE(c.last_message_at, '') DESC",
		ownerID,
	)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Row, len(rows))
	for _, row := range rows {
		key := bookingKey(asString(row["platform"]), asString(row["contact_id"]))
		if _, exists := out[key]; !exists {
			out[key] = row
		}
	}
	return out, nil
}

func analyticsCustomer(platform, contactID, createdAt, lastActivity string, profile, conversation Row) AnalyticsCustomer {
	item := AnalyticsCustomer{
		Platform:       platform,
		ContactID:      contactID,
		CreatedAt:      createdAt,
		LastActivityAt: lastActivity,
		Labels:         []string{},
		LabelCodes:     []string{},
	}
	if conversation != nil {
		item.ConversationID = asString(conversation["id"])
		item.BotID = asString(conversation["bot_id"])
		item.ContactName = asString(conversation["contact_name"])
		if item.LastActivityAt == "" {
			item.LastActivityAt = asString(conversation["last_message_at"])
		}
	}
	if profile != nil {
		item.DisplayName = asString(profile["display_name"])
		item.Phone = asString(profile["phone"])
		item.PurchasedAt = asString(profile["purchased_at"])
		item.LabelCodes = customerLabelsFromJSON(asString(profile["tags_json"]))
	}
	if item.DisplayName == "" {
		item.DisplayName = item.ContactName
	}
	if item.DisplayName == "" {
		item.DisplayName = item.Phone
	}
	if item.DisplayName == "" {
		item.DisplayName = contactID
	}
	return item
}

func applyAnalyticsLabelNames(item *AnalyticsCustomer, labels []CustomerLabel) {
	byCode := map[string]string{}
	byName := map[string]string{}
	for _, label := range labels {
		byCode[label.Code] = label.Name
		byName[strings.ToLower(label.Name)] = label.Name
	}
	names := make([]string, 0, len(item.LabelCodes))
	for _, value := range item.LabelCodes {
		if name, ok := byCode[value]; ok {
			names = append(names, name)
			continue
		}
		if name, ok := byName[strings.ToLower(value)]; ok {
			names = append(names, name)
			continue
		}
		names = append(names, value)
	}
	item.Labels = names
}

// labelStats aggregates the in-memory customer list per label. Purchase state
// comes from the same profile rows the table renders, so no extra query runs.
func labelStats(customers []AnalyticsCustomer, labels []CustomerLabel) []AnalyticsLabelStat {
	byCode := map[string]string{}
	byName := map[string]string{}
	stats := make(map[string]*AnalyticsLabelStat, len(labels))
	for _, label := range labels {
		key := strings.ToLower(strings.TrimSpace(label.Code))
		if key == "" {
			continue
		}
		byCode[key] = label.Code
		byName[strings.ToLower(strings.TrimSpace(label.Name))] = label.Code
		stats[label.Code] = &AnalyticsLabelStat{Code: label.Code, Name: label.Name}
	}
	for _, customer := range customers {
		seen := map[string]bool{}
		for _, value := range customer.LabelCodes {
			key := strings.ToLower(strings.TrimSpace(value))
			if key == "" {
				continue
			}
			code, ok := byCode[key]
			if !ok {
				code, ok = byName[key]
			}
			if !ok || seen[code] {
				continue
			}
			seen[code] = true
			stat := stats[code]
			stat.Customers++
			if customer.PurchasedAt != "" {
				stat.Purchased++
			}
		}
	}
	out := make([]AnalyticsLabelStat, 0, len(stats))
	for _, stat := range stats {
		if stat.Customers == 0 {
			continue
		}
		stat.ConversionRate = float64(stat.Purchased) / float64(stat.Customers) * 100
		out = append(out, *stat)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Customers != out[j].Customers {
			return out[i].Customers > out[j].Customers
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func filterAnalyticsCustomers(items []AnalyticsCustomer, query, platform, labelCode string) []AnalyticsCustomer {
	q := strings.ToLower(strings.TrimSpace(query))
	platform = strings.TrimSpace(platform)
	labelCode = strings.TrimSpace(labelCode)
	out := make([]AnalyticsCustomer, 0, len(items))
	for _, item := range items {
		if platform != "" && item.Platform != platform {
			continue
		}
		if labelCode != "" {
			found := false
			for _, value := range item.LabelCodes {
				if value == labelCode {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if q != "" {
			haystack := strings.ToLower(item.DisplayName + " " + item.Phone + " " +
				item.ContactID + " " + item.ContactName)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		out = append(out, item)
	}
	return out
}
