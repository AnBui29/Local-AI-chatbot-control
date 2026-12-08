package store

import (
	"encoding/json"
	"strings"

	"botcontrolplane/internal/jsonx"
)

func customerLabelsFromJSON(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var values []any
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return []string{}
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		name, ok := value.(string)
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func containsCustomerLabel(values []string, want string) bool {
	for _, value := range values {
		if value == want || strings.EqualFold(value, want) {
			return true
		}
	}
	return false
}

// hasCompletedLabel accepts both the stable code and the legacy display name so
// purchased_at survives databases written before label codes were introduced.
func hasCompletedLabel(values []string) bool {
	return containsCustomerLabel(values, OrderCompletedCode) ||
		containsCustomerLabel(values, OrderCompletedLabel)
}

// ContactProfile is the operator-editable CRM record for one contact. Contact
// id and platform stay immutable because they are the routing key.
type ContactProfile struct {
	DisplayName string
	Phone       string
	Email       string
	Gender      string
	Age         int
	Avatar      string
	Address     string
	Country     string
	Notes       string
	TagsJSON    string
	PurchasedAt string
}

func (db *DB) GetContactProfile(ownerID, platform, contactID string) (Row, error) {
	return db.QueryOne(
		"SELECT * FROM contact_profiles WHERE owner_id = ? AND platform = ? AND contact_id = ?",
		ownerID, platform, contactID,
	)
}

// SaveContactProfile upserts every editable field. The API always sends the
// full record, so clearing a field is an explicit empty string, not "keep old".
func (db *DB) SaveContactProfile(ownerID, platform, contactID string, profile ContactProfile) (Row, error) {
	tags := profile.TagsJSON
	if tags == "" {
		tags = "[]"
	}
	now := jsonx.Now()
	// purchased_at is a timestamp, not a boolean: it is set the first time the
	// completed label appears and preserved across later edits. Removing the
	// label clears it so the customer leaves the purchased table.
	var purchasedAt any
	if hasCompletedLabel(customerLabelsFromJSON(tags)) {
		purchasedAt = now
		existing, err := db.GetContactProfile(ownerID, platform, contactID)
		if err != nil {
			return nil, err
		}
		if existing != nil && asString(existing["purchased_at"]) != "" {
			purchasedAt = asString(existing["purchased_at"])
		}
	}
	_, err := db.Exec(
		"INSERT INTO contact_profiles (owner_id, platform, contact_id, display_name, phone, email, gender, "+
			"age, avatar, address, country, notes, tags_json, purchased_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(owner_id, platform, contact_id) DO UPDATE SET "+
			"display_name = excluded.display_name, phone = excluded.phone, email = excluded.email, "+
			"gender = excluded.gender, age = excluded.age, avatar = excluded.avatar, "+
			"address = excluded.address, country = excluded.country, notes = excluded.notes, tags_json = excluded.tags_json, "+
			"purchased_at = excluded.purchased_at, updated_at = excluded.updated_at",
		ownerID, platform, contactID, profile.DisplayName, profile.Phone, profile.Email,
		profile.Gender, profile.Age, profile.Avatar, profile.Address, profile.Country, profile.Notes, tags,
		purchasedAt, now, now,
	)
	if err != nil {
		return nil, err
	}
	return db.GetContactProfile(ownerID, platform, contactID)
}

// UpsertContactIdentity fills the shared CRM name/avatar from a platform
// conversation without overwriting values the operator already saved. The
// profile is keyed by owner/platform/contact, so every bot of the same owner
// sees the same customer identity.
func (db *DB) UpsertContactIdentity(ownerID, platform, contactID, name, avatar string) error {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(contactID) == "" {
		return nil
	}
	now := jsonx.Now()
	_, err := db.Exec(
		"INSERT INTO contact_profiles (owner_id, platform, contact_id, display_name, avatar, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(owner_id, platform, contact_id) DO UPDATE SET "+
			"display_name = COALESCE(NULLIF(contact_profiles.display_name, ''), excluded.display_name), "+
			"avatar = COALESCE(NULLIF(contact_profiles.avatar, ''), excluded.avatar), "+
			"updated_at = excluded.updated_at",
		ownerID, platform, contactID, strings.TrimSpace(name), strings.TrimSpace(avatar), now, now,
	)
	return err
}

// SetContactGender stores the one-time inferred gender and marks the profile as
// checked so a failed/unknown detection is not retried on every reply.
func (db *DB) SetContactGender(ownerID, platform, contactID, gender, checkedAt string) error {
	if strings.TrimSpace(ownerID) == "" || strings.TrimSpace(contactID) == "" {
		return nil
	}
	now := jsonx.Now()
	_, err := db.Exec(
		"INSERT INTO contact_profiles (owner_id, platform, contact_id, gender, gender_checked_at, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(owner_id, platform, contact_id) DO UPDATE SET "+
			"gender = excluded.gender, gender_checked_at = excluded.gender_checked_at, "+
			"updated_at = excluded.updated_at",
		ownerID, platform, contactID, strings.TrimSpace(gender), strings.TrimSpace(checkedAt), now, now,
	)
	return err
}

// CustomerLabels returns the stable codes currently attached to a profile.
func (db *DB) CustomerLabels(ownerID, platform, contactID string) ([]string, error) {
	profile, err := db.GetContactProfile(ownerID, platform, contactID)
	if err != nil || profile == nil {
		return []string{}, err
	}
	return customerLabelsFromJSON(asString(profile["tags_json"])), nil
}

// SetCustomerLabels replaces the label set while preserving every other CRM
// field. Values may be codes or names; they are resolved against the owner's
// current table and unknown values are rejected.
func (db *DB) SetCustomerLabels(ownerID, platform, contactID string, labels []string) (Row, error) {
	codes, err := db.ResolveCustomerLabelCodes(ownerID, labels)
	if err != nil {
		return nil, err
	}
	// One profile row stores the codes as JSON; cap the selection so a request
	// cannot bloat it with hundreds of labels.
	if len(codes) > 30 {
		return nil, ErrLabelSelection
	}
	existing, err := db.GetContactProfile(ownerID, platform, contactID)
	if err != nil {
		return nil, err
	}
	profile := ContactProfile{}
	if existing != nil {
		profile = ContactProfile{
			DisplayName: asString(existing["display_name"]),
			Phone:       asString(existing["phone"]),
			Email:       asString(existing["email"]),
			Gender:      asString(existing["gender"]),
			Age:         asInt(existing["age"]),
			Avatar:      asString(existing["avatar"]),
			Address:     asString(existing["address"]),
			Country:     asString(existing["country"]),
			Notes:       asString(existing["notes"]),
		}
	}
	raw, err := json.Marshal(codes)
	if err != nil {
		return nil, err
	}
	profile.TagsJSON = string(raw)
	return db.SaveContactProfile(ownerID, platform, contactID, profile)
}

// SetContactCountry writes only the detected country, leaving every operator
// field intact. The language plugins call it after classifying the first turn.
// displayName seeds a new profile so saving the drawer does not blank the
// conversation name; an existing profile keeps its operator-edited name.
func (db *DB) SetContactCountry(ownerID, platform, contactID, country, displayName string) error {
	country = strings.ToUpper(strings.TrimSpace(country))
	if ownerID == "" || platform == "" || contactID == "" || country == "" {
		return nil
	}
	now := Now()
	_, err := db.Exec(
		"INSERT INTO contact_profiles (owner_id, platform, contact_id, display_name, country, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?) "+
			"ON CONFLICT(owner_id, platform, contact_id) DO UPDATE SET "+
			"country = excluded.country, updated_at = excluded.updated_at",
		ownerID, platform, contactID, displayName, country, now, now,
	)
	return err
}
