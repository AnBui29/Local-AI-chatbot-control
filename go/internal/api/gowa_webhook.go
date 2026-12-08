package api

import (
	"io"

	"botcontrolplane/internal/apierr"
)

// receiveGOWAWebhook accepts GOWA's native webhook shape on
// POST /api/webhooks/whatsapp/gowa. The raw body is passed through untouched
// because the HMAC signature covers the exact bytes GOWA sent.
func (a *App) receiveGOWAWebhook(c *Ctx) *apierr.Error {
	raw, err := io.ReadAll(io.LimitReader(c.R.Body, 32<<20))
	if err != nil {
		return apierr.Unexpected(err)
	}
	result, apiErr := a.Webhooks.IntakeGOWA(raw, c.R.Header, c.R.RemoteAddr)
	if apiErr != nil {
		return apiErr
	}
	return c.respond(result)
}
