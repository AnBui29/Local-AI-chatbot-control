package features

import "testing"

func TestStripRichMarkup(t *testing.T) {
	cases := map[string]string{
		"":                "",
		"Xin chào bạn":    "Xin chào bạn",
		"giá 2 < 3 triệu": "giá 2 < 3 triệu",
		`<text color="success" weight="medium" size="sm">OPTION 1 · RECOMMENDED</text>`:                                                     "OPTION 1 · RECOMMENDED",
		`<title size="lg" color="default">Ha Giang & Cao Bang – 5 Days</title>`:                                                             "Ha Giang & Cao Bang – 5 Days",
		`<AsyncImageGroup query={["a","b"]} aspectRatio="5:4" layout="bento"/>`:                                                             "",
		`<b>đậm</b> và <strong>nữa</strong>`:                                                                                                "đậm và nữa",
		"Giới thiệu tour:\n\n<text color=\"success\">OPTION 1</text>\n<title>Tour 5 ngày</title>\n<AsyncImageGroup query={[\"hagiang\"]}/>": "Giới thiệu tour:\n\nOPTION 1\nTour 5 ngày",
	}
	for input, want := range cases {
		if got := StripRichMarkup(input); got != want {
			t.Fatalf("StripRichMarkup(%q) = %q, want %q", input, got, want)
		}
	}
}
