package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/jsonx"
	"botcontrolplane/internal/proxy"
	"botcontrolplane/internal/store"
)

const maxProxyLatencyMS = 5000

func proxyView(record store.ProxyRecord, found bool, botCount int) map[string]any {
	configured := found && record.Proxy.Host != ""
	view := map[string]any{
		"id":           record.ID,
		"label":        record.Label,
		"configured":   configured,
		"verified":     found && record.Status == "verified",
		"status":       record.Status,
		"scheme":       record.Proxy.Scheme,
		"host":         record.Proxy.Host,
		"port":         record.Proxy.Port,
		"username":     record.Proxy.Username,
		"has_password": record.PasswordEncrypted != "",
		"country_code": record.CountryCode,
		"country_name": record.CountryName,
		"exit_ip":      record.ExitIP,
		"latency_ms":   record.LatencyMS,
		"checked_at":   record.CheckedAt,
		"last_error":   record.LastError,
		"bot_count":    botCount,
		"url":          "",
	}
	if configured {
		view["url"] = record.Proxy.Redacted()
	}
	return view
}

func (a *App) listMyProxies(c *Ctx) *apierr.Error {
	items, err := a.DB.ListProxies(asString(c.User["id"]))
	if err != nil {
		return apierr.Unexpected(err)
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		count, _ := a.DB.CountBotsUsingProxy(item.ID)
		out = append(out, proxyView(item, true, count))
	}
	return c.respond(map[string]any{"items": out})
}

func (a *App) createMyProxy(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	normalized, apiErr := normalizeProxyBody(c.Body())
	if apiErr != nil {
		return apiErr
	}
	count, err := a.DB.Count("SELECT COUNT(*) AS c FROM proxies WHERE owner_id = ?", userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	label := strings.TrimSpace(asString(c.Body()["label"]))
	if label == "" {
		label = "Proxy " + strconv.Itoa(count+1)
	}
	check, apiErr := checkProxy(c, normalized)
	if apiErr != nil {
		return apiErr
	}
	record := store.ProxyRecord{
		ID:          jsonx.NewID("px"),
		OwnerID:     userID,
		Label:       label,
		Proxy:       normalized,
		Status:      "verified",
		CountryCode: check.CountryCode,
		CountryName: check.CountryName,
		ExitIP:      check.IP,
		LatencyMS:   check.LatencyMS,
		CheckedAt:   check.CheckedAt.UTC().Format(jsonx.TimeFormat),
	}
	if err := a.DB.SaveProxy(record); err != nil {
		return apierr.Unexpected(err)
	}
	return c.respond(map[string]any{"ok": true, "proxy": proxyView(record, true, 0)})
}

func (a *App) updateMyProxy(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	proxyID := c.Param("proxy_id")
	record, found, err := a.DB.GetProxy(userID, proxyID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found {
		return apierr.Raise("PROXY_NOT_FOUND", nil)
	}
	active, err := a.DB.Count(
		"SELECT COUNT(*) AS c FROM bots WHERE proxy_id = ? AND deleted_at IS NULL "+
			"AND activity_status IN ('running','starting','stopping')", proxyID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if active > 0 {
		return apierr.Raise("BOT_MUST_STOP", map[string]any{
			"message": "Tắt tất cả bot đang dùng proxy này trước khi sửa proxy.",
		})
	}
	normalized, apiErr := normalizeProxyBody(c.Body())
	if apiErr != nil {
		return apiErr
	}
	label := strings.TrimSpace(asString(c.Body()["label"]))
	if label == "" {
		label = record.Label
	}
	check, apiErr := checkProxy(c, normalized)
	if apiErr != nil {
		return apiErr
	}
	record.Label = label
	record.Proxy = normalized
	record.Status = "verified"
	record.CountryCode = check.CountryCode
	record.CountryName = check.CountryName
	record.ExitIP = check.IP
	record.LatencyMS = check.LatencyMS
	record.CheckedAt = check.CheckedAt.UTC().Format(jsonx.TimeFormat)
	if err := a.DB.SaveProxy(record); err != nil {
		return apierr.Unexpected(err)
	}
	a.Manager.ResetProxyGOWA(proxyID)
	count, _ := a.DB.CountBotsUsingProxy(proxyID)
	return c.respond(map[string]any{"ok": true, "proxy": proxyView(record, true, count)})
}

// checkMyProxy re-runs the connectivity check against the proxy already stored
// for the signed-in user, using the encrypted password. It lets a user reconnect
// after a restart or a transient network failure without re-entering credentials.
func (a *App) checkMyProxy(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	proxyID := c.Param("proxy_id")
	record, found, err := a.DB.GetProxy(userID, proxyID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found {
		return apierr.Raise("PROXY_NOT_FOUND", nil)
	}
	if record.Proxy.Host == "" || record.Proxy.Port <= 0 {
		return apierr.Raise("PROXY_CHECK_FAILED", map[string]any{
			"message": "Proxy chưa được cấu hình đầy đủ.",
			"proxy":   proxyView(record, true, 0),
		})
	}
	value, ok := record.Value()
	if !ok {
		return apierr.Raise("PROXY_CHECK_FAILED", map[string]any{
			"message": "Không giải mã được mật khẩu proxy đã lưu. Hãy nhập lại mật khẩu.",
			"proxy":   proxyView(record, true, 0),
		})
	}
	check, apiErr := checkProxy(c, value)
	if apiErr != nil {
		message := asString(apiErr.Detail["message"])
		if message == "" {
			message = apiErr.Error()
		}
		_ = a.DB.MarkProxyFailed(record.ID, message)
		return apiErr
	}
	if err := a.DB.MarkProxyVerified(record.ID, check); err != nil {
		return apierr.Unexpected(err)
	}
	if record.Status != "verified" {
		a.Manager.ResetProxyGOWA(record.ID)
	}
	updated, _, err := a.DB.GetProxy(userID, proxyID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	count, _ := a.DB.CountBotsUsingProxy(proxyID)
	return c.respond(map[string]any{"ok": true, "proxy": proxyView(updated, true, count)})
}

func (a *App) deleteMyProxy(c *Ctx) *apierr.Error {
	userID := asString(c.User["id"])
	proxyID := c.Param("proxy_id")
	record, found, err := a.DB.GetProxy(userID, proxyID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if !found {
		return apierr.Raise("PROXY_NOT_FOUND", nil)
	}
	count, err := a.DB.CountBotsUsingProxy(proxyID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	if count > 0 {
		return apierr.Raise("PROXY_IN_USE", map[string]any{
			"count":   count,
			"message": "Proxy đang được bot sử dụng. Chuyển các bot sang proxy khác trước khi xoá.",
		})
	}
	if err := a.DB.DeleteProxy(userID, proxyID); err != nil {
		return apierr.Unexpected(err)
	}
	a.Manager.ResetProxyGOWA(proxyID)
	return c.respond(map[string]any{"ok": true, "deleted": record.ID})
}

func (a *App) listAdminProxies(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	items, err := a.DB.ListAllProxies()
	if err != nil {
		return apierr.Unexpected(err)
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		view := proxyView(item.ProxyRecord, true, item.BotCount)
		view["user_id"] = item.OwnerID
		view["username"] = item.Username
		view["display_name"] = item.DisplayName
		out = append(out, view)
	}
	return c.respond(map[string]any{"items": out})
}

// adminProxyCredentials returns the full proxy endpoints (host, port, username
// and decrypted password) for one user. It is admin-only and audited because
// it reveals secrets that are never included in the normal proxy list.
func (a *App) adminProxyCredentials(c *Ctx) *apierr.Error {
	if apiErr := c.requireAdmin(); apiErr != nil {
		return apiErr
	}
	userID := strings.TrimSpace(c.Query("user_id"))
	if userID == "" {
		return apierr.Raise("VALIDATION_BODY_INVALID", map[string]any{"field": "user_id"})
	}
	items, err := a.DB.ListProxies(userID)
	if err != nil {
		return apierr.Unexpected(err)
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		count, _ := a.DB.CountBotsUsingProxy(item.ID)
		view := proxyView(item, true, count)
		password, ok := a.DB.RevealProxyPassword(item)
		view["password"] = password
		view["password_available"] = ok
		out = append(out, view)
	}
	a.audit("security.proxy_credentials_viewed",
		fmt.Sprintf("%s xem thông tin đăng nhập proxy của %s", asString(c.User["username"]), userID), "")
	return c.respond(map[string]any{"items": out})
}

func normalizeProxyBody(payload map[string]any) (proxy.Proxy, *apierr.Error) {
	normalized, err := proxy.Normalize(proxy.Input{
		Raw:      asString(payload["raw"]),
		Scheme:   asString(payload["scheme"]),
		Host:     asString(payload["host"]),
		Port:     asString(payload["port"]),
		Username: asString(payload["username"]),
		Password: asString(payload["password"]),
	})
	if err != nil {
		return proxy.Proxy{}, apierr.Raise("PROXY_CHECK_FAILED", map[string]any{
			"message": err.Error(),
			"proxy":   map[string]any{"url": ""},
		})
	}
	return normalized, nil
}

func checkProxy(c *Ctx, value proxy.Proxy) (proxy.CheckResult, *apierr.Error) {
	ctx, cancel := context.WithTimeout(c.R.Context(), 20*time.Second)
	defer cancel()
	check, err := proxy.Check(ctx, value, 15*time.Second)
	if err != nil {
		return proxy.CheckResult{}, apierr.Raise("PROXY_CHECK_FAILED", map[string]any{
			"message": err.Error(),
			"proxy":   map[string]any{"url": value.Redacted()},
		})
	}
	if check.LatencyMS > maxProxyLatencyMS {
		return proxy.CheckResult{}, apierr.Raise("PROXY_CHECK_FAILED", map[string]any{
			"message": "Proxy quá chậm để chạy bot ổn định. Vui lòng chọn proxy khác.",
			"proxy": map[string]any{
				"url":          value.Redacted(),
				"country_code": check.CountryCode,
				"country_name": check.CountryName,
				"exit_ip":      check.IP,
				"latency_ms":   check.LatencyMS,
			},
		})
	}
	return check, nil
}
