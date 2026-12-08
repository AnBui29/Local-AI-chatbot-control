package timers

import (
	"strings"
	"testing"

	"botcontrolplane/internal/realtime"
)

func inbound(body string) Message  { return Message{Direction: "inbound", Body: body} }
func outbound(body string) Message { return Message{Direction: "outbound", Body: body} }

func TestDetect(t *testing.T) {
	cases := []struct {
		name        string
		messages    []Message
		window      int
		threshold   int
		wantNil     bool
		wantLevel   string
		wantSignal  string
		wantSignals int
	}{
		{
			name:     "no messages",
			messages: nil,
			window:   12, threshold: 3,
			wantNil: true,
		},
		{
			name:     "only outbound messages",
			messages: []Message{outbound("refund now")},
			window:   12, threshold: 3,
			wantNil: true,
		},
		{
			name:     "blank inbound bodies",
			messages: []Message{inbound("   ")},
			window:   12, threshold: 3,
			wantNil: true,
		},
		{
			name:     "one money mention is medium",
			messages: []Message{inbound("Please refund my deposit")},
			window:   12, threshold: 3,
			wantLevel: "medium", wantSignal: "nhắc 1 lần tới tiền/cọc/hoàn/huỷ", wantSignals: 1,
		},
		{
			name: "two money mentions are high",
			messages: []Message{
				inbound("I want a refund"),
				inbound("otherwise I will do a chargeback"),
			},
			window: 12, threshold: 3,
			wantLevel: "high", wantSignal: "nhắc 2 lần tới tiền/cọc/hoàn/huỷ", wantSignals: 1,
		},
		{
			name:     "anger is medium",
			messages: []Message{inbound("This is unacceptable")},
			window:   12, threshold: 3,
			wantLevel: "medium", wantSignal: "1 tin bức xúc/khiếu nại", wantSignals: 1,
		},
		{
			name: "repeated question reaches threshold",
			messages: []Message{
				inbound("How much does the tour cost?"),
				inbound("How much does the tour cost"),
				inbound("How much does this tour cost?"),
			},
			window: 12, threshold: 3,
			wantLevel: "high", wantSignal: "câu hỏi lặp lại 3 lần", wantSignals: 1,
		},
		{
			name: "two repeated questions stay under threshold",
			messages: []Message{
				inbound("What time is the tour?"),
				inbound("What time is the tour?"),
			},
			window: 12, threshold: 3,
			wantNil: true,
		},
		{
			name: "old signals outside the window are ignored",
			messages: []Message{
				inbound("ok"),
				inbound("thanks"),
				inbound("great"),
				inbound("hello"),
				inbound("I want a refund"),
			},
			window: 4, threshold: 3,
			wantNil: true,
		},
		{
			name: "wider window sees the same signal",
			messages: []Message{
				inbound("ok"),
				inbound("thanks"),
				inbound("great"),
				inbound("hello"),
				inbound("I want a refund"),
			},
			window: 5, threshold: 3,
			wantLevel: "medium", wantSignal: "nhắc 1 lần tới tiền/cọc/hoàn/huỷ", wantSignals: 1,
		},
		{
			name:     "vietnamese money phrase",
			messages: []Message{inbound("Tôi muốn hoàn tiền")},
			window:   12, threshold: 3,
			wantLevel: "medium", wantSignal: "nhắc 1 lần tới tiền/cọc/hoàn/huỷ", wantSignals: 1,
		},
		{
			name:     "vietnamese anger phrase",
			messages: []Message{inbound("Tôi rất thất vọng")},
			window:   12, threshold: 3,
			wantLevel: "medium", wantSignal: "1 tin bức xúc/khiếu nại", wantSignals: 1,
		},
		{
			name:     "ascii vietnamese spelling works",
			messages: []Message{inbound("toi muon hoan tien")},
			window:   12, threshold: 3,
			wantLevel: "medium", wantSignal: "nhắc 1 lần tới tiền/cọc/hoàn/huỷ", wantSignals: 1,
		},
		{
			name:     "keyword inside a longer word is not a hit",
			messages: []Message{inbound("huyền")},
			window:   12, threshold: 3,
			wantNil: true,
		},
		{
			name:     "keyword prefix inside a longer word is not a hit",
			messages: []Message{inbound("scampi")},
			window:   12, threshold: 3,
			wantNil: true,
		},
		{
			name:     "word suffix matches like python \\w*",
			messages: []Message{inbound("refundable")},
			window:   12, threshold: 3,
			wantLevel: "medium", wantSignal: "nhắc 1 lần tới tiền/cọc/hoàn/huỷ", wantSignals: 1,
		},
		{
			name:     "a single question is not an escalation",
			messages: []Message{inbound("Bao nhiêu tiền?")},
			window:   12, threshold: 3,
			wantNil: true,
		},
		{
			name: "money and anger combine into one high severity",
			messages: []Message{
				inbound("This is terrible, I want a refund"),
				inbound("Nobody answers me, I am furious"),
			},
			window: 12, threshold: 3,
			wantLevel: "high", wantSignal: "nhắc 1 lần", wantSignals: 2,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result := Detect(testCase.messages, testCase.window, testCase.threshold)
			if testCase.wantNil {
				if result != nil {
					t.Fatalf("Detect = %#v, want nil", result)
				}
				return
			}
			if result == nil {
				t.Fatal("Detect = nil, want a detection")
			}
			if result.Severity != testCase.wantLevel {
				t.Fatalf("severity = %q, want %q", result.Severity, testCase.wantLevel)
			}
			if len(result.Signals) != testCase.wantSignals {
				t.Fatalf("signals = %#v, want %d", result.Signals, testCase.wantSignals)
			}
			if !strings.Contains(result.Reason, testCase.wantSignal) {
				t.Fatalf("reason = %q, want substring %q", result.Reason, testCase.wantSignal)
			}
			if result.Reason != strings.Join(result.Signals, "; ") {
				t.Fatalf("reason = %q, want signals joined", result.Reason)
			}
		})
	}
}

func TestCountRepeatsJaccard(t *testing.T) {
	cases := []struct {
		name      string
		questions []string
		want      int
	}{
		{name: "empty", questions: nil, want: 0},
		{
			name:      "identical questions",
			questions: []string{"How much is the tour?", "How much is the tour?"},
			want:      2,
		},
		{
			name: "jaccard at exactly 0.6 counts",
			questions: []string{
				"Can you send the price list today?",
				"Can you send the price list tomorrow?",
			},
			want: 2,
		},
		{
			name: "unrelated questions do not group",
			questions: []string{
				"Can you send the price list today?",
				"Where is the meeting point?",
			},
			want: 1,
		},
		{
			name:      "stopwords and punctuation normalise away",
			questions: []string{"Hello, how are you?", "hello how are you"},
			want:      2,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := countRepeats(testCase.questions); got != testCase.want {
				t.Fatalf("countRepeats = %d, want %d", got, testCase.want)
			}
		})
	}
}

// TestDetectMatchesPythonCases pins the outputs produced by the Python oracle
// (apps/control_plane/escalation.detect) for the same single message.
func TestDetectMatchesPythonCases(t *testing.T) {
	money := "nhắc 1 lần tới tiền/cọc/hoàn/huỷ"
	anger := "1 tin bức xúc/khiếu nại"
	cases := []struct {
		text   string
		level  string
		signal string
	}{
		{text: "HỦY ĐƠN", level: "medium", signal: money},
		{text: "ĐẶT CỌC", level: "medium", signal: money},
		{text: "phá giá", level: "medium", signal: money},
		{text: "tôi bị lừa đảo", level: "medium", signal: money},
		{text: "huỷ", level: "medium", signal: money},
		{text: "hủy", level: "medium", signal: money},
		{text: "huy", level: "medium", signal: money},
		{text: "không trả lời", level: "medium", signal: anger},
		{text: "didn't answer", level: "medium", signal: anger},
		{text: "not answering", level: "medium", signal: anger},
		{text: "frustrated", level: "medium", signal: anger},
		{text: "worst service ever", level: "medium", signal: anger},
		// No escalation: single questions and keywords inside longer words.
		{text: "giá bao nhiêu"},
		{text: "sao"},
		{text: "saigon"},
		{text: "o dau"},
		{text: "ở đâu"},
		{text: "Bao nhiêu tiền?"},
		{text: "What time is the tour?"},
	}
	for _, testCase := range cases {
		t.Run(testCase.text, func(t *testing.T) {
			result := Detect([]Message{inbound(testCase.text)}, 12, 3)
			if testCase.level == "" {
				if result != nil {
					t.Fatalf("Detect(%q) = %#v, want nil", testCase.text, result)
				}
				return
			}
			if result == nil {
				t.Fatalf("Detect(%q) = nil, want %s", testCase.text, testCase.level)
			}
			if result.Severity != testCase.level || len(result.Signals) != 1 ||
				result.Signals[0] != testCase.signal {
				t.Fatalf("Detect(%q) = %#v, want %s / %q",
					testCase.text, result, testCase.level, testCase.signal)
			}
		})
	}
}

func TestNormalizeAndSignature(t *testing.T) {
	if got := normalize("  Hello,   WORLD!! "); got != "hello world" {
		t.Fatalf("normalize = %q", got)
	}
	if got := normalize("Đặt cọc?"); got != "đặt cọc" {
		t.Fatalf("normalize unicode = %q", got)
	}
	sig := signature("This is the refund request")
	for _, word := range []string{"this", "is", "the"} {
		if sig[word] {
			t.Fatalf("signature kept stopword or short word %q: %#v", word, sig)
		}
	}
	for _, word := range []string{"refund", "request"} {
		if !sig[word] {
			t.Fatalf("signature dropped %q: %#v", word, sig)
		}
	}
}

func TestEscalationJobWritesStateAndEvent(t *testing.T) {
	db := newTestDB(t)
	insertBot(t, db, "b_1",
		`{"escalation_guard":{"enabled":true,"config":{"window":12,"repeat_threshold":3,"cooldown_minutes":45}}}`,
		"running", "connected")
	lastAt := idleStamp(1)
	insertConversation(t, db, "c_1", "b_1", "ct_1", lastAt, "needs_reply")
	insertMessage(t, db, "m_1", "c_1", "inbound", "contact", "This is terrible, refund me now", lastAt)
	insertMessage(t, db, "m_2", "c_1", "inbound", "contact", "I am furious, this is unacceptable", lastAt)

	hub := realtime.NewHub(nil)
	sub := hub.Subscribe("u_1", true)
	timers := New(db, hub, nil, &fakeAI{}, testRegistry(t), nil)

	timers.RunEscalationOnce()

	insight, err := db.GetConversationInsight("c_1")
	if err != nil {
		t.Fatalf("GetConversationInsight: %v", err)
	}
	escalation, ok := insight["escalation"].(map[string]any)
	if !ok {
		t.Fatalf("no escalation state stored: %#v", insight)
	}
	if !asBool(escalation["needs_staff"]) {
		t.Fatalf("needs_staff = false: %#v", escalation)
	}
	if got := asString(escalation["severity"]); got != "high" {
		t.Fatalf("severity = %q, want high", got)
	}
	if got := asString(escalation["source_message_at"]); got != lastAt {
		t.Fatalf("source_message_at = %q, want %q", got, lastAt)
	}
	if asString(escalation["checked_at"]) == "" {
		t.Fatal("checked_at not stored")
	}
	if asBool(escalation["resolved"]) {
		t.Fatal("new escalation must not be resolved")
	}
	signals, _ := escalation["signals"].([]any)
	if len(signals) != 2 {
		t.Fatalf("signals = %#v, want money + anger", signals)
	}

	labels, err := db.ListConversationLabels("c_1")
	if err != nil {
		t.Fatalf("ListConversationLabels: %v", err)
	}
	if len(labels) != 1 || asString(labels[0]["label"]) != EscalationLabel ||
		asString(labels[0]["source"]) != "escalation" {
		t.Fatalf("labels = %#v, want the escalation label", labels)
	}
	published := strings.Join(drainEvents(sub), "\n")
	if !strings.Contains(published, "conversation.escalation") {
		t.Fatalf("missing conversation.escalation event: %s", published)
	}

	// Same latest message: the job must not evaluate or notify twice.
	timers.RunEscalationOnce()
	if events := drainEvents(sub); len(events) != 0 {
		t.Fatalf("duplicate notification for the same message: %#v", events)
	}
}
