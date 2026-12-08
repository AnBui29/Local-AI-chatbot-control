package api

import (
	"fmt"
	"net/http"
	"strconv"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/behavior"
	"botcontrolplane/internal/store"
)

// observeBehavior is the single global anti-spam checkpoint for authenticated
// mutating requests. It records the action, evaluates the behavior score and,
// on a new violation, records the durable 3-strike warning/block. Warning
// responses still execute the action; the X-Behavior-Warning header lets the
// browser show the blocking acknowledgement dialog.
func (a *App) observeBehavior(r *http.Request, w http.ResponseWriter) (func(), *apierr.Error) {
	if a.behavior == nil {
		return nil, nil
	}
	raw, _ := r.Context().Value(rawKey).(store.Row)
	userID := asString(raw["id"])
	if userID == "" {
		return nil, nil
	}
	info := behavior.Classify(r.Method, r.URL.Path)
	if !info.Track {
		return nil, nil
	}
	release := a.behavior.Begin(userID)
	decision := a.behavior.Observe(userID, info.Key, info.Weight, info.Noise)
	if !decision.Trip || a.DB == nil {
		return release, nil
	}

	username := asString(raw["username"])
	blockable := asString(raw["role"]) != "admin"
	reason := decision.Stats.Reason()
	state, err := a.DB.RecordClickAbuse(userID, info.Key, reason, blockable)
	if err != nil {
		if a.Logger != nil {
			a.Logger.Warn("behavior record failed", "user_id", userID, "error", err)
		}
		return release, nil
	}
	if state.Blocked {
		a.audit("security.behavior_blocked",
			fmt.Sprintf("%s bị chặn do chuỗi thao tác bất thường: %s", username, reason), "")
		return release, apierr.Raise("USER_BLOCKED", map[string]any{
			"reason":     "Tài khoản đã bị tạm chặn do vượt giới hạn thao tác. Liên hệ quản trị viên để được mở chặn.",
			"detail":     state.Reason,
			"violations": state.Violations,
		})
	}
	a.audit("security.behavior_warning",
		fmt.Sprintf("%s bị cảnh cáo %d/%d: %s", username, state.Violations, store.ClickAbuseLimit, reason), "")
	w.Header().Set("X-Behavior-Warning", strconv.Itoa(state.Violations))
	w.Header().Set("X-Behavior-Score", strconv.FormatFloat(decision.Stats.Score, 'f', 1, 64))
	return release, nil
}
