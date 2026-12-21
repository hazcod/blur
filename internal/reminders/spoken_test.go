package reminders

import "testing"

func TestParseSpokenDelaysAndParticles(t *testing.T) {
	now, zone := dutchNow(t)
	for _, tc := range []struct{ input, title, due string }{
		{"remind me to turn the heating on tomorrow", "turn the heating on", "2026-11-17 09:00"},
		{"remind me to turn the heating on at 6", "turn the heating on", "2026-11-16 18:00"},
		{"remind me to turn the heating on friday", "turn the heating", "2026-11-20 09:00"},
		{"remind me in half an hour to call mama", "call mama", "2026-11-16 16:00"},
		{"remind me to call mama in a quarter of an hour", "call mama", "2026-11-16 15:45"},
		{"remind me in an hour and a half to call mama", "call mama", "2026-11-16 17:00"},
	} {
		draft, err := Parse(tc.input, now, "Europe/Brussels")
		if err != nil || draft.Reminder == nil || draft.Missing != "" {
			t.Errorf("%q: %+v %v", tc.input, draft, err)
			continue
		}
		if due := draft.Reminder.DueAt.In(zone).Format("2006-01-02 15:04"); draft.Title != tc.title || due != tc.due {
			t.Errorf("%q: title=%q due=%q; want %q %q", tc.input, draft.Title, due, tc.title, tc.due)
		}
	}
}

func TestDutchTimed(t *testing.T) {
	for text, want := range map[string]bool{
		"vergeet niet om 18:00 te bellen": true, "vergeet niet morgen te bellen": true,
		"vergeet niet te bellen over een half uur":       true,
		"vergeet niet om de vuilbakken buiten te zetten": false,
	} {
		if DutchTimed(text) != want {
			t.Errorf("DutchTimed(%q) = %v, want %v", text, !want, want)
		}
	}
}
