package store

import (
	"database/sql"
	"errors"
	"time"
)

const (
	PluginRunClaimed        = "claimed"
	PluginRunSucceeded      = "succeeded"
	PluginRunFailed         = "failed"
	PluginRunSkipped        = "skipped"
	PluginRunBlocked        = "blocked"
	PluginRunRetryScheduled = "retry_scheduled"
	PluginRunDisabled       = "disabled"
)

type PluginRunParams struct {
	RunKey         string
	BotID          string
	ConversationID string
	SourceKey      string
	Plugin         string
	BindingID      string
	Hook           string
	ConfigVersion  int
	ConfigRevision int
	PlanHash       string
	Attempt        int
	LeaseToken     string
	Fence          int
	LeaseUntilMS   int64
}

// ClaimPluginRun creates the audit row for one logical plugin run. The unique
// run_key is the dedupe fence: a replay gets the existing row instead of a
// second side effect.
func (db *DB) ClaimPluginRun(params PluginRunParams) (Row, bool, error) {
	if params.Attempt <= 0 {
		params.Attempt = 1
	}
	nowMS := time.Now().UTC().UnixMilli()
	result, err := db.Exec("INSERT INTO plugin_runs (run_key, bot_id, conversation_id, source_key, plugin, "+
		"binding_id, hook, config_version, config_revision, plan_hash, status, result_json, attempt, "+
		"lease_token, fence, lease_until_ms, started_at_ms, created_at_ms) "+
		"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'claimed', '{}', ?, ?, ?, ?, ?, ?) "+
		"ON CONFLICT(run_key) DO NOTHING",
		params.RunKey, params.BotID, params.ConversationID, params.SourceKey, params.Plugin,
		params.BindingID, params.Hook, params.ConfigVersion, params.ConfigRevision, params.PlanHash,
		params.Attempt, params.LeaseToken, params.Fence, params.LeaseUntilMS, nowMS, nowMS)
	if err != nil {
		return nil, false, err
	}
	affected, _ := result.RowsAffected()
	row, err := db.GetPluginRun(params.RunKey)
	if err != nil {
		return nil, false, err
	}
	return row, affected == 1, nil
}

func (db *DB) GetPluginRun(runKey string) (Row, error) {
	row, err := db.QueryOne("SELECT * FROM plugin_runs WHERE run_key = ?", runKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return row, err
}

// ReleasePluginRunLease makes a failed attempt retryable immediately without
// turning it into a terminal outcome.
func (db *DB) ReleasePluginRunLease(runKey, leaseToken string, fence int) error {
	_, err := db.Exec("UPDATE plugin_runs SET lease_token = NULL, lease_until_ms = 0 "+
		"WHERE run_key = ? AND status = 'claimed' AND lease_token = ? AND fence = ?",
		runKey, leaseToken, fence)
	return err
}

// ReclaimPluginRun takes over a claimed run whose lease expired. A terminal row
// is never reclaimed.
func (db *DB) ReclaimPluginRun(runKey, leaseToken string, fence int, leaseUntilMS int64) (bool, error) {
	nowMS := time.Now().UTC().UnixMilli()
	res, err := db.Exec("UPDATE plugin_runs SET lease_token = ?, fence = ?, lease_until_ms = ?, "+
		"attempt = attempt + 1, started_at_ms = ? "+
		"WHERE run_key = ? AND status = 'claimed' AND (lease_until_ms IS NULL OR lease_until_ms < ?)",
		leaseToken, fence, leaseUntilMS, nowMS, runKey, nowMS)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected == 1, nil
}

// CompletePluginRun applies a terminal outcome once. A replay cannot overwrite
// a terminal row, and a mismatched lease cannot steal another worker's run.
func (db *DB) CompletePluginRun(runKey, status string, result any, errorCode, leaseToken string, fence int) (bool, error) {
	if status == PluginRunClaimed {
		return false, errors.New("terminal status required")
	}
	resultJSON, err := marshalJSON(result)
	if err != nil {
		return false, err
	}
	nowMS := time.Now().UTC().UnixMilli()
	var code any
	if errorCode != "" {
		code = errorCode
	}
	res, err := db.Exec("UPDATE plugin_runs SET status = ?, result_json = ?, error_code = ?, "+
		"lease_token = NULL, lease_until_ms = NULL, finished_at_ms = ? "+
		"WHERE run_key = ? AND status = 'claimed' AND fence = ? AND (lease_token = ? OR ? = '')",
		status, resultJSON, code, nowMS, runKey, fence, leaseToken, leaseToken)
	if err != nil {
		return false, err
	}
	affected, _ := res.RowsAffected()
	return affected == 1, nil
}
