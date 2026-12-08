package api

import (
	"botcontrolplane/internal/apierr"
	"botcontrolplane/internal/countries"
)

func (a *App) listCountries(c *Ctx) *apierr.Error {
	return c.respond(map[string]any{"items": countries.All()})
}
