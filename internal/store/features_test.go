package store

import (
	"testing"
	"time"
)

func TestOpeningHours(t *testing.T) {
	day := Hours{Name: "office", Timezone: "Asia/Karachi", Days: []string{"mon", "tue"}, Start: "09:00", End: "17:00",
		Holidays: []string{"2026-12-15"}, Open: "ext:1001", Closed: "voicemail:1001"}
	night := day
	night.Start, night.End, night.Holidays = "22:00", "06:00", nil
	for _, h := range []*Hours{&day, &night} {
		if err := h.Prepare(); err != nil {
			t.Fatal(err)
		}
	}
	zone, _ := time.LoadLocation("Asia/Karachi")
	at := func(d, hour int) time.Time { return time.Date(2026, 12, d, hour, 30, 0, 0, zone) }
	for _, c := range []struct {
		h    Hours
		t    time.Time
		open bool
	}{
		{day, at(14, 9), true},    // Monday morning
		{day, at(14, 8), false},   // before opening
		{day, at(14, 17), false},  // after closing
		{day, at(15, 10), false},  // holiday
		{day, at(16, 10), false},  // Wednesday
		{night, at(14, 23), true}, // Monday night
		{night, at(15, 3), true},  // still Monday's shift
		{night, at(16, 3), true},  // Tuesday's shift
		{night, at(14, 3), false}, // Sunday's shift does not exist
		{night, at(14, 12), false},
	} {
		if got := c.h.IsOpen(c.t); got != c.open {
			t.Errorf("%s-%s at %s: open=%v, want %v", c.h.Start, c.h.End, c.t.Format("Mon 15:04"), got, c.open)
		}
	}
}

func TestForwardAndBlockedRules(t *testing.T) {
	e := Extension{Number: "1001", Password: "a-long-password", Forward: Forward{Always: "1001"}}
	if e.Prepare("r", nil) == nil {
		t.Error("forwarding to itself accepted")
	}
	b := Blocked{Name: "spam", Number: "+1900*"}
	if err := b.Prepare(); err != nil || !b.Matches("+19005550100") || b.Matches("+1800") {
		t.Errorf("prefix block: %v", err)
	}
	if ValidDestination("trunk:x") || !ValidDestination("ivr:main") {
		t.Error("destination rules")
	}
}
