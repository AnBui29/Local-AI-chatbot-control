package features

import (
	"strings"
	"time"
)

// gmt7 is Vietnam/Thailand/Cambodia time, the zone every schedule plugin config
// is documented in (docs/HUONG_DAN_PLUGIN.md). Python uses a fixed +07:00 zone
// too, so no tzdata is needed on Windows.
var gmt7 = time.FixedZone("GMT+7", 7*60*60)

// PowerSchedule applies the “schedule_power“ plugin to the current time and
// reports whether the bot should be running.
//
// The second return value is false when the plugin is disabled or its config is
// unusable; the caller must then leave the bot alone. Mirrors
// shared/features/engine.py:power_schedule.
func PowerSchedule(resolved map[string]Entry, now time.Time) (bool, bool) {
	entry, ok := resolved["schedule_power"]
	if !ok || !entry.Enabled {
		return false, false
	}
	onHour, onMinute, ok := parseHHMM(entry.Config["on_time"])
	if !ok {
		return false, false
	}
	offHour, offMinute, ok := parseHHMM(entry.Config["off_time"])
	if !ok {
		return false, false
	}
	onMinutes := onHour*60 + onMinute
	offMinutes := offHour*60 + offMinute
	if onMinutes == offMinutes {
		return false, false
	}
	moment := now.In(gmt7)
	minutes := moment.Hour()*60 + moment.Minute()
	if onMinutes < offMinutes {
		return onMinutes <= minutes && minutes < offMinutes, true
	}
	// Window crosses midnight: on 22:00, off 06:00 means 22:00-23:59 and
	// 00:00-05:59 are "on".
	return minutes >= onMinutes || minutes < offMinutes, true
}

// parseHHMM accepts H:MM and HH:MM with a 00:00-23:59 range.
func parseHHMM(value any) (int, int, bool) {
	text, ok := value.(string)
	if !ok {
		return 0, 0, false
	}
	text = strings.TrimSpace(text)
	if len(text) < 4 || len(text) > 5 {
		return 0, 0, false
	}
	colon := -1
	for index := 0; index < len(text); index++ {
		switch {
		case text[index] == ':':
			if colon >= 0 {
				return 0, 0, false
			}
			colon = index
		case text[index] < '0' || text[index] > '9':
			return 0, 0, false
		}
	}
	if colon < 1 || colon > 2 {
		return 0, 0, false
	}
	if len(text)-colon-1 != 2 {
		return 0, 0, false
	}
	hour := 0
	for index := 0; index < colon; index++ {
		hour = hour*10 + int(text[index]-'0')
	}
	minute := int(text[colon+1]-'0')*10 + int(text[colon+2]-'0')
	if hour > 23 || minute > 59 {
		return 0, 0, false
	}
	return hour, minute, true
}
