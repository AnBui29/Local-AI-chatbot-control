package worker

import "testing"

func TestZaloSentMessageIDHandlesBothResultShapes(t *testing.T) {
	cases := map[string]map[string]any{
		"nested zca-js result": {
			"ok": true,
			"result": map[string]any{
				"message": map[string]any{"msgId": float64(12345)},
			},
		},
		"flat connector result": {"ok": true, "id": "67890"},
		"top-level message": {
			"ok":      true,
			"message": map[string]any{"msgId": "24680"},
		},
	}
	want := map[string]string{
		"nested zca-js result":  "12345",
		"flat connector result": "67890",
		"top-level message":     "24680",
	}
	for name, result := range cases {
		if got := zaloSentMessageID(result); got != want[name] {
			t.Fatalf("%s: id = %q, want %q", name, got, want[name])
		}
	}
}
