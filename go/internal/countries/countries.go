// Package countries provides the ISO 3166-1 country list used by the customer
// profile and the language plugins. The JSON file is sorted by Vietnamese name.
package countries

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

//go:embed countries.json
var raw []byte

// Country is one selectable country. Language is the primary ISO 639-1 code and
// LanguageName is the English name the AI prompt understands.
type Country struct {
	Code         string `json:"code"`
	Name         string `json:"name"`
	NameEN       string `json:"name_en"`
	Language     string `json:"language"`
	LanguageName string `json:"language_name"`
}

var (
	once   sync.Once
	list   []Country
	byCode map[string]Country
)

func load() {
	once.Do(func() {
		_ = json.Unmarshal(raw, &list)
		byCode = make(map[string]Country, len(list))
		for _, country := range list {
			byCode[country.Code] = country
		}
	})
}

// All returns every country in display order. The slice is copied so callers
// cannot mutate the package cache.
func All() []Country {
	load()
	out := make([]Country, len(list))
	copy(out, list)
	return out
}

// ByCode looks up a country by its two-letter ISO code.
func ByCode(code string) (Country, bool) {
	load()
	country, ok := byCode[strings.ToUpper(strings.TrimSpace(code))]
	return country, ok
}

// LanguageName returns the primary language name for a country code, or "".
func LanguageName(code string) string {
	country, ok := ByCode(code)
	if !ok {
		return ""
	}
	return country.LanguageName
}

// LanguageCode returns the primary ISO 639-1 language code for a country, or "".
func LanguageCode(code string) string {
	country, ok := ByCode(code)
	if !ok {
		return ""
	}
	return country.Language
}
