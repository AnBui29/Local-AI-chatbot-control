package features

import (
	"testing"
	"time"
)

func TestParseHHMM(t *testing.T) {
	cases := []struct {
		value    any
		hour     int
		minute   int
		expected bool
	}{
		{"07:30", 7, 30, true},
		{"7:30", 7, 30, true},
		{"00:00", 0, 0, true},
		{"23:59", 23, 59, true},
		{"24:00", 0, 0, false},
		{"12:60", 0, 0, false},
		{"0730", 0, 0, false},
		{"", 0, 0, false},
		{nil, 0, 0, false},
		{730, 0, 0, false},
		{"07:3", 0, 0, false},
		{"7h30", 0, 0, false},
	}
	for _, testCase := range cases {
		hour, minute, ok := parseHHMM(testCase.value)
		if ok != testCase.expected {
			t.Fatalf("parseHHMM(%v) ok = %v, want %v", testCase.value, ok, testCase.expected)
		}
		if ok && (hour != testCase.hour || minute != testCase.minute) {
			t.Fatalf("parseHHMM(%v) = %d:%d, want %d:%d",
				testCase.value, hour, minute, testCase.hour, testCase.minute)
		}
	}
}

// gmt7Moment builds a time that is wall-clock HH:MM in GMT+7.
func gmt7Moment(hour, minute int) time.Time {
	return time.Date(2026, 10, 20, hour, minute, 0, 0, gmt7)
}

func TestPowerScheduleSameDayWindow(t *testing.T) {
	resolved := map[string]Entry{
		"schedule_power": {Enabled: true, Config: map[string]any{
			"on_time": "08:00", "off_time": "17:00",
		}},
	}
	cases := []struct {
		hour, minute int
		expected     bool
	}{
		{7, 59, false},
		{8, 0, true},
		{12, 30, true},
		{16, 59, true},
		{17, 0, false},
		{23, 0, false},
	}
	for _, testCase := range cases {
		desired, applies := PowerSchedule(resolved, gmt7Moment(testCase.hour, testCase.minute))
		if !applies {
			t.Fatalf("window should apply at %02d:%02d", testCase.hour, testCase.minute)
		}
		if desired != testCase.expected {
			t.Fatalf("at %02d:%02d desired = %v, want %v",
				testCase.hour, testCase.minute, desired, testCase.expected)
		}
	}
}

func TestPowerScheduleOvernightWindow(t *testing.T) {
	resolved := map[string]Entry{
		"schedule_power": {Enabled: true, Config: map[string]any{
			"on_time": "22:00", "off_time": "06:00",
		}},
	}
	cases := []struct {
		hour, minute int
		expected     bool
	}{
		{21, 59, false},
		{22, 0, true},
		{23, 59, true},
		{0, 0, true},
		{5, 59, true},
		{6, 0, false},
		{12, 0, false},
	}
	for _, testCase := range cases {
		desired, applies := PowerSchedule(resolved, gmt7Moment(testCase.hour, testCase.minute))
		if !applies || desired != testCase.expected {
			t.Fatalf("at %02d:%02d desired = %v (applies %v), want %v",
				testCase.hour, testCase.minute, desired, applies, testCase.expected)
		}
	}
}

func TestPowerScheduleUsesGMT7(t *testing.T) {
	resolved := map[string]Entry{
		"schedule_power": {Enabled: true, Config: map[string]any{
			"on_time": "08:00", "off_time": "17:00",
		}},
	}
	// 01:00 UTC is 08:00 in GMT+7, so the window must be open.
	utc := time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	desired, applies := PowerSchedule(resolved, utc)
	if !applies || !desired {
		t.Fatalf("01:00 UTC should be inside an 08:00-17:00 GMT+7 window: desired=%v applies=%v", desired, applies)
	}
}

func TestPowerScheduleDisabledOrInvalid(t *testing.T) {
	cases := []map[string]Entry{
		nil,
		{},
		{"schedule_power": {Enabled: false, Config: map[string]any{"on_time": "08:00", "off_time": "17:00"}}},
		{"schedule_power": {Enabled: true, Config: map[string]any{}}},
		{"schedule_power": {Enabled: true, Config: map[string]any{"on_time": "08:00", "off_time": "08:00"}}},
		{"schedule_power": {Enabled: true, Config: map[string]any{"on_time": "bad", "off_time": "17:00"}}},
	}
	for _, resolved := range cases {
		if _, applies := PowerSchedule(resolved, gmt7Moment(12, 0)); applies {
			t.Fatalf("schedule should not apply for %#v", resolved)
		}
	}
}
