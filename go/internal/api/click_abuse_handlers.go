package api

import (
	"fmt"
	"strings"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/store"
)

// reportClickAbuse records one rapid-click burst reported by the browser. The
// endpoint is intentionally small: the client detects the burst, the server
// owns the counter and the block decision so clearing localStorage or editing
// the page cannot lift it.
func clickAbuseReason(action string) string {
	if action == "gửi yêu cầu liên tục" {
		return "Gửi yêu cầu liên tục tới máy chủ, vượt quá giới hạn sử dụng."
	}
	return "Bấm liên tục vào " + action + " quá nhiều lần, vượt quá giới hạn sử dụng."
}

func (a *App) recordClickAbuse(userID, action string, blockable bool) (store.ClickAbuseState, error) {
	if a.DB == nil || userID == "" {
		return store.ClickAbuseState{}, nil
	}
	return a.DB.RecordClickAbuse(userID, action, clickAbuseReason(action), blockable)
}

func (a *App) reportClickAbuse(c *Ctx) *apierr.Error {
	userID := asString(c.Raw["id"])
	if userID == "" {
		return apierr.Raise("AUTH_REQUIRED", nil)
	}
	action := strings.TrimSpace(asString(c.Body()["action"]))
	if action == "" {
		action = "thao tác"
	}
	action = truncate(action, 120)
	reason := clickAbuseReason(action)
	blockable := asString(c.Raw["role"]) != "admin"
	state, err := a.DB.RecordClickAbuse(userID, action, reason, blockable)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if state.Blocked {
		a.audit("security.click_blocked",
			"Tài khoản "+asString(c.Raw["username"])+" bị chặn do bấm liên tục ("+action+").", "")
	} else {
		a.audit("security.click_warning", fmt.Sprintf(
			"%s bấm liên tục %s (cảnh cáo %d/%d).",
			asString(c.Raw["username"]), action, state.Violations, store.ClickAbuseLimit), "")
	}
	return c.respond(map[string]any{
		"violations": state.Violations,
		"limit":      store.ClickAbuseLimit,
		"blocked":    state.Blocked,
		"warning":    state.Violations,
		"reason":     state.Reason,
	})
}

// unblockClickAbuse lets an administrator return a blocked account to normal
// and reset the violation counter after reviewing it.
func (a *App) unblockClickAbuse(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	userID := c.Param("user_id")
	target, err := a.DB.GetUserRaw(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if target == nil {
		return apierr.Raise("USER_NOT_FOUND", nil)
	}
	if err := a.DB.UnblockClickAbuse(userID); err != nil {
		return apierr.Unexpected(err)
	}
	username := asString(target["username"])
	a.audit("user.click_unblocked",
		asString(c.Raw["username"])+" đã mở chặn tài khoản "+username+" và đặt lại bộ đếm vi phạm.", "")
	return c.respond(map[string]any{
		"updated":          true,
		"user_id":          userID,
		"username":         username,
		"click_violations": 0,
		"click_blocked":    false,
	})
}
