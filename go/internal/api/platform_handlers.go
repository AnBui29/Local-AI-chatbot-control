package api

import (
	"net/http"
	"time"

	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/canonical"
)

// platformCapabilities exposes the adapter limits so the UI and plugin editor
// never hardcode a second copy of Messenger's window or Zalo's text limit.
func (a *App) platformCapabilities(c *Ctx) *apierr.Error {
	names := []string{"whatsapp", "zalo", "messenger"}
	items := make([]map[string]any, 0, len(names))
	for _, name := range names {
		adapter, ok := canonical.For(name)
		if !ok {
			continue
		}
		caps := adapter.Capabilities()
		items = append(items, map[string]any{
			"platform":         name,
			"max_text_len":     caps.MaxTextLen,
			"max_image_bytes":  caps.MaxImageBytes,
			"max_video_bytes":  caps.MaxVideoBytes,
			"max_file_bytes":   caps.MaxFileBytes,
			"supports_groups":  caps.SupportsGroups,
			"supports_typing":  caps.SupportsTyping,
			"supports_read":    caps.SupportsRead,
			"supports_reply":   caps.SupportsReply,
			"supports_buttons": caps.SupportsButtons,
			"requires_mention": caps.RequiresMention,
			"window_seconds":   int(caps.Window / time.Second),
			"session_state":    adapter.Session(),
		})
	}
	writeJSON(c.W, http.StatusOK, map[string]any{"platforms": items})
	return nil
}
