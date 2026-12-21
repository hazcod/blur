package client

import (
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/storage"
)

func TestLastUsedWindow(t *testing.T) {
	zone := time.FixedZone("CET", 3600)
	today := time.Date(2026, 11, 16, 0, 0, 0, 0, zone)
	plan := assistant.Plan{AppIDs: []string{"com.apple.Terminal"}}
	day := func(back int) time.Time { return today.AddDate(0, 0, -back) }
	terminal := []activity.Segment{{AppID: "com.apple.terminal"}}
	other := []activity.Segment{{AppID: "com.apple.mail"}}

	// Terminal was used four and nine days ago: four days ago is the last time.
	lister := func(used map[time.Time][]activity.Segment, fail map[time.Time]error) func(start, end time.Time) ([]activity.Segment, error) {
		return func(start, end time.Time) ([]activity.Segment, error) {
			if !end.Equal(start.AddDate(0, 0, 1)) {
				t.Fatalf("window %v..%v is not one local day", start, end)
			}
			return used[start], fail[start]
		}
	}
	used := map[time.Time][]activity.Segment{day(1): other, day(4): terminal, day(9): terminal}
	start, end, scoped, looked, err := lastUsedWindow(plan, today, zone, lister(used, nil))
	if err != nil || !start.Equal(day(4)) || !end.Equal(day(3)) || len(scoped) != 1 || looked != 3 {
		t.Fatalf("last used = %v..%v scoped=%d looked=%d err=%v, want four days ago", start, end, len(scoped), looked, err)
	}

	// Two days ago holds more activity than one read may list. Whether
	// Terminal was used then is unknown, so no earlier day is the last time.
	unlisted := map[time.Time]error{day(2): &storage.StoreError{Code: storage.Invalid}}
	start, _, scoped, looked, err = lastUsedWindow(plan, today, zone, lister(used, unlisted))
	if err != nil || !start.IsZero() || scoped != nil || looked != 0 {
		t.Fatalf("with an unlisted day: start=%v scoped=%d looked=%d err=%v, want no claim", start, len(scoped), looked, err)
	}

	// Not used in the days looked at.
	start, _, _, looked, err = lastUsedWindow(plan, today, zone, lister(map[time.Time][]activity.Segment{day(appLookbackDays + 1): terminal}, nil))
	if err != nil || !start.IsZero() || looked != appLookbackDays {
		t.Fatalf("unused app: start=%v looked=%d err=%v, want %d days ruled out", start, looked, err, appLookbackDays)
	}

	// Any other failure is the question's failure.
	changing := map[time.Time]error{day(1): ErrMemoryChanging}
	if _, _, _, _, err = lastUsedWindow(plan, today, zone, lister(used, changing)); !errors.Is(err, ErrMemoryChanging) {
		t.Fatalf("err = %v, want the read's error", err)
	}
}
