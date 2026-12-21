package reminders

import (
	"testing"
	"time"

	"github.com/hazcod/blur/internal/tasks"
)

// Monday 16 November 2026, 15:30 in Brussels.
func dutchNow(t *testing.T) (time.Time, *time.Location) {
	t.Helper()
	zone, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Fatal(err)
	}
	return time.Date(2026, 11, 16, 15, 30, 0, 0, zone), zone
}

func TestParseDutch(t *testing.T) {
	now, zone := dutchNow(t)
	for _, tc := range []struct{ input, title, due, missing string }{
		{"herinner me morgen om 9 uur aan de tandarts", "tandarts", "2026-11-17 09:00", ""},
		{"Herinner mij eraan morgen om 9u de tandarts te bellen", "de tandarts te bellen", "2026-11-17 09:00", ""},
		{"herinner me eraan om mama te bellen om 17:30", "mama te bellen", "2026-11-16 17:30", ""},
		{"herinner me aan de tandarts overmorgen om 14.15", "tandarts", "2026-11-18 14:15", ""},
		{"herinner me op vrijdag aan het rapport.", "rapport", "2026-11-20 09:00", ""},
		{"herinner me zondag om 10 uur om de planten water te geven", "de planten water te geven", "2026-11-22 10:00", ""},
		{"herinner me vanavond om de vuilnis buiten te zetten", "de vuilnis buiten te zetten", "2026-11-16 20:00", ""},
		{"herinner me om 8 uur 's avonds aan de was", "de was", "2026-11-16 20:00", ""},
		{"herinner me over 20 minuten om te stretchen", "te stretchen", "2026-11-16 15:50", ""},
		{"herinner me over een uur aan de soep", "soep", "2026-11-16 16:30", ""},
		{"herinner me morgenochtend aan de post alsjeblieft", "post", "2026-11-17 09:00", ""},
		{"herinner me op 3 december aan de keuring", "keuring", "2026-12-03 09:00", ""},
		{"herinner me volgende vrijdag aan de huur", "huur", "2026-11-20 09:00", ""},
		{"herinner me over een half uur aan de was", "de was", "2026-11-16 16:00", ""},
		{"herinner me over een kwartier aan de soep", "soep", "2026-11-16 15:45", ""},
		{"herinner me aan de soep over anderhalf uur", "soep", "2026-11-16 17:00", ""},
		{"herinner me aan de tandarts", "tandarts", "", "time"},
		{"herinner me morgen om half 10 aan de tandarts", "tandarts", "", "time"},
		{"herinner me volgende week aan de tandarts", "tandarts", "", "time"},
		{"herinner me morgen om 9 uur", "", "2026-11-17 09:00", "title"},
		{"herinner me", "", "", "title"},
	} {
		draft, err := Parse(tc.input, now, "Europe/Brussels")
		if err != nil {
			t.Errorf("%q: %v", tc.input, err)
			continue
		}
		due := ""
		if draft.Reminder != nil {
			due = draft.Reminder.DueAt.In(zone).Format("2006-01-02 15:04")
		}
		if draft.Title != tc.title || due != tc.due || draft.Missing != tc.missing {
			t.Errorf("%q: title=%q due=%q missing=%q; want %q %q %q", tc.input, draft.Title, due, draft.Missing, tc.title, tc.due, tc.missing)
		}
	}
	draft, err := Parse("herinner me elke vrijdag aan de vuilnis", now, "Europe/Brussels")
	if err != nil || draft.Reminder == nil || draft.Reminder.Repeat != tasks.Weekly {
		t.Fatalf("weekly reminder: %+v %v", draft, err)
	}
}

func TestContinueDutchTimeReply(t *testing.T) {
	now, zone := dutchNow(t)
	for _, tc := range []struct{ input, reply, due string }{
		{"herinner me aan de tandarts", "morgen om 9 uur", "2026-11-17 09:00"},
		{"herinner me morgen om half 10 aan de tandarts", "om 9:30", "2026-11-17 09:30"},
	} {
		draft, err := Parse(tc.input, now, "Europe/Brussels")
		if err != nil {
			t.Fatal(err)
		}
		draft, err = Continue(draft, tc.reply, now, "Europe/Brussels")
		if err != nil || draft.Reminder == nil || draft.Missing != "" || draft.Reminder.DueAt.In(zone).Format("2006-01-02 15:04") != tc.due {
			t.Errorf("%q then %q: %+v %v", tc.input, tc.reply, draft, err)
		}
	}
}

func TestParseDropsDeadlineWord(t *testing.T) {
	now, _ := dutchNow(t)
	for input, title := range map[string]string{
		"remind me to send the deck by friday":     "send the deck",
		"remind me to send the deck before friday": "send the deck",
		"remind me to finish it until friday":      "finish it",
		"remind me to drop by tomorrow":            "drop by",
	} {
		draft, err := Parse(input, now, "Europe/Brussels")
		if err != nil || draft.Title != title || draft.Reminder == nil {
			t.Errorf("%q: %+v %v; want title %q", input, draft, err, title)
		}
	}
}
