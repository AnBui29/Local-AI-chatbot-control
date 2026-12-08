package api

import (
	"fmt"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/behavior"
	"botcontrolplane/internal/store"
)

// reportBehaviorClick feeds UI-only interactions (sidebar navigation, tabs,
// dialogs) into the same global behavior tracker. These clicks do not change
// server data, so without this endpoint switching between navigation buttons
// would never accumulate risk.
func (a *App) reportBehaviorClick(c *Ctx) *apierr.Error {
	userID := asString(c.Raw["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	action := strings.TrimSpace(asString(c.Body()["action"]))
	if action == "" {
		action = "giao diện"
	}
	action = truncate(action, 80)
	if a.behavior == nil || a.DB == nil {
		return c.respond(map[string]any{"violations": 0, "warning": 0, "blocked": false})
	}

	release := a.behavior.Begin(userID)
	decision := a.behavior.Observe(userID, behavior.UIKey(action), 0.1, false)
	release()

	current := asInt(c.Raw["click_violations"])
	if !decision.Trip {
		return c.respond(map[string]any{
			"violations": current,
			"warning":    0,
			"blocked":    false,
		})
	}

	blockable := asString(c.Raw["role"]) != "admin"
	reason := decision.Stats.Reason()
	state, err := a.DB.RecordClickAbuse(userID, "giao diện: "+action, reason, blockable)
	if err != nil {
		return apierr.Unexpected(err)
	}
	username := asString(c.Raw["username"])
	if state.Blocked {
		a.audit("security.behavior_blocked",
			fmt.Sprintf("%s bị chặn do thao tác giao diện liên tục: %s", username, reason), "")
		return c.respond(map[string]any{
			"violations": state.Violations,
			"limit":      store.ClickAbuseLimit,
			"warning":    state.Violations,
			"blocked":    true,
			"reason":     "Tài khoản đã bị tạm chặn do vượt giới hạn thao tác. Liên hệ quản trị viên để được mở chặn.",
			"detail":     state.Reason,
		})
	}
	a.audit("security.behavior_warning",
		fmt.Sprintf("%s bị cảnh cáo %d/%d: %s", username, state.Violations, store.ClickAbuseLimit, reason), "")
	return c.respond(map[string]any{
		"violations": state.Violations,
		"limit":      store.ClickAbuseLimit,
		"warning":    state.Violations,
		"blocked":    false,
		"reason":     state.Reason,
	})
}
