package store

import (
	"errors"
	"fmt"
	"strings"

	"botcontrolplane/internal/jsonx"
)

// Scenario is one operator quick message shown in the "Kịch bản" library and
// in the composer picker. Scenarios are account-scoped: the same library is
// available in every bot the operator can open.
type Scenario struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Keywords  string `json:"keywords"`
	SortOrder int    `json:"sort_order"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// MaxScenariosPerOwner bounds the operator quick-message library so a client
// cannot grow the table without limit.
const MaxScenariosPerOwner = 300

// ErrScenarioLimit is returned when the library would exceed the cap.
var ErrScenarioLimit = errors.New("scenario limit reached")

type ScenarioParams struct {
	Title     string
	Body      string
	Keywords  string
	SortOrder int
}

type ScenarioPatch struct {
	Title     *string
	Body      *string
	Keywords  *string
	SortOrder *int
}

func normalizeScenarioKeywords(value string) string {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '\t'
	})
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		keyword := strings.TrimSpace(part)
		if keyword == "" {
			continue
		}
		key := strings.ToLower(keyword)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, keyword)
	}
	return strings.Join(out, ", ")
}

func scenarioTitle(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			runes := []rune(line)
			if len(runes) > 70 {
				return string(runes[:70]) + "…"
			}
			return line
		}
	}
	return "Tin nhắn nhanh"
}

func (db *DB) ListScenarios(ownerID, query string) ([]Scenario, error) {
	sql := "SELECT id, title, body, keywords, sort_order, created_at, updated_at " +
		"FROM scenarios WHERE owner_id = ?"
	args := []any{ownerID}
	if q := strings.TrimSpace(query); q != "" {
		like := likePattern(q)
		sql += ` AND title LIKE ? ESCAPE '\'`
		args = append(args, like)
	}
	sql += " ORDER BY sort_order ASC, updated_at DESC, id ASC LIMIT 500"
	rows, err := db.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	out := make([]Scenario, 0, len(rows))
	for _, row := range rows {
		out = append(out, Scenario{
			ID:        asString(row["id"]),
			Title:     asString(row["title"]),
			Body:      asString(row["body"]),
			Keywords:  asString(row["keywords"]),
			SortOrder: asInt(row["sort_order"]),
			CreatedAt: asString(row["created_at"]),
			UpdatedAt: asString(row["updated_at"]),
		})
	}
	return out, nil
}

func (db *DB) GetScenario(ownerID, scenarioID string) (*Scenario, error) {
	row, err := db.QueryOne("SELECT id, title, body, keywords, sort_order, created_at, updated_at "+
		"FROM scenarios WHERE owner_id = ? AND id = ?", ownerID, scenarioID)
	if err != nil || row == nil {
		return nil, err
	}
	return &Scenario{
		ID:        asString(row["id"]),
		Title:     asString(row["title"]),
		Body:      asString(row["body"]),
		Keywords:  asString(row["keywords"]),
		SortOrder: asInt(row["sort_order"]),
		CreatedAt: asString(row["created_at"]),
		UpdatedAt: asString(row["updated_at"]),
	}, nil
}

func (db *DB) CreateScenario(ownerID string, params ScenarioParams) (*Scenario, error) {
	created, err := db.CreateScenarios(ownerID, []ScenarioParams{params})
	if err != nil {
		return nil, err
	}
	if len(created) == 0 {
		return nil, nil
	}
	return &created[0], nil
}

// CreateScenarios inserts a batch atomically. AI generation uses it so a
// partially-written library is never shown when one row fails validation.
func (db *DB) CreateScenarios(ownerID string, items []ScenarioParams) ([]Scenario, error) {
	if len(items) == 0 {
		return []Scenario{}, nil
	}
	if len(items) > 100 {
		return nil, fmt.Errorf("too many scenarios in one batch")
	}
	existing, err := db.Count("SELECT COUNT(*) AS c FROM scenarios WHERE owner_id = ?", ownerID)
	if err != nil {
		return nil, err
	}
	if existing+len(items) > MaxScenariosPerOwner {
		return nil, ErrScenarioLimit
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := Now()
	created := make([]Scenario, 0, len(items))
	for index, params := range items {
		body := strings.TrimSpace(params.Body)
		title := strings.TrimSpace(params.Title)
		if title == "" {
			title = scenarioTitle(body)
		}
		order := params.SortOrder
		if order == 0 {
			order = index
		}
		scenarioID := jsonx.NewID("sc")
		if _, err := tx.Exec("INSERT INTO scenarios (id, owner_id, title, body, keywords, sort_order, created_at, updated_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			scenarioID, ownerID, title, body, normalizeScenarioKeywords(params.Keywords),
			order, now, now); err != nil {
			return nil, err
		}
		created = append(created, Scenario{
			ID: scenarioID, Title: title, Body: body,
			Keywords: normalizeScenarioKeywords(params.Keywords), SortOrder: order,
			CreatedAt: now, UpdatedAt: now,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return created, nil
}

func (db *DB) UpdateScenario(ownerID, scenarioID string, patch ScenarioPatch) (*Scenario, error) {
	sets := []string{}
	args := []any{}
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title == "" {
			existing, err := db.GetScenario(ownerID, scenarioID)
			if err != nil {
				return nil, err
			}
			if existing != nil {
				title = scenarioTitle(existing.Body)
			}
		}
		sets = append(sets, "title = ?")
		args = append(args, title)
	}
	if patch.Body != nil {
		body := strings.TrimSpace(*patch.Body)
		sets = append(sets, "body = ?")
		args = append(args, body)
		if patch.Title == nil {
			// Keep the title in sync when it was derived automatically. A custom
			// title is never overwritten by a body edit.
			existing, err := db.GetScenario(ownerID, scenarioID)
			if err != nil {
				return nil, err
			}
			if existing != nil && existing.Title == scenarioTitle(existing.Body) {
				sets = append(sets, "title = ?")
				args = append(args, scenarioTitle(body))
			}
		}
	}
	if patch.Keywords != nil {
		sets = append(sets, "keywords = ?")
		args = append(args, normalizeScenarioKeywords(*patch.Keywords))
	}
	if patch.SortOrder != nil {
		sets = append(sets, "sort_order = ?")
		args = append(args, *patch.SortOrder)
	}
	if len(sets) == 0 {
		return db.GetScenario(ownerID, scenarioID)
	}
	sets = append(sets, "updated_at = ?")
	args = append(args, Now(), ownerID, scenarioID)
	if _, err := db.Exec("UPDATE scenarios SET "+joinSets(sets)+" WHERE owner_id = ? AND id = ?", args...); err != nil {
		return nil, err
	}
	return db.GetScenario(ownerID, scenarioID)
}

func (db *DB) DeleteScenario(ownerID, scenarioID string) (bool, error) {
	existing, err := db.GetScenario(ownerID, scenarioID)
	if err != nil {
		return false, err
	}
	if existing == nil {
		return false, nil
	}
	if _, err := db.Exec("DELETE FROM scenarios WHERE owner_id = ? AND id = ?", ownerID, scenarioID); err != nil {
		return false, err
	}
	return true, nil
}
