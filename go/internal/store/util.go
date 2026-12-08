package store

import (
	"encoding/json"

	"botcontrolplane/internal/jsonx"
)

func marshalJSON(value any) (string, error) {
	raw, err := jsonx.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func loadJSONList(value any) []any {
	text := asString(value)
	if text == "" {
		return []any{}
	}
	var decoded []any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		return []any{}
	}
	if decoded == nil {
		return []any{}
	}
	return decoded
}

func loadJSONObject(value any) map[string]any {
	text := asString(value)
	if text == "" {
		return map[string]any{}
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(text), &decoded); err != nil || decoded == nil {
		return map[string]any{}
	}
	return decoded
}
