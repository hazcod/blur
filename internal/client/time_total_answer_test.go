package client

import (
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
)

// A time total names a handful of apps. They must be the ones the time went
// to, not the first few in the report's alphabetical order.
func TestTimeTotalNamesTheMostUsedApps(t *testing.T) {
	minutes := func(n int) int64 { return int64(time.Duration(n) * time.Minute) }
	// Ordered by key, as every report is.
	report := activity.ReportResult{Eligible: minutes(151), Apps: []activity.Bucket{
		{Key: "com.apple.finder", Duration: minutes(1)},
		{Key: "com.apple.mail", Duration: minutes(20)},
		{Key: "com.apple.notes", Duration: minutes(2)},
		{Key: "com.apple.terminal", Duration: minutes(5)},
		{Key: "com.kagi.kagimacos", Duration: minutes(3)},
		{Key: "com.tinyspeck.slackmacgap", Duration: minutes(30)},
		{Key: "notion.id", Duration: minutes(90)},
	}}
	answer, handled, err := directTimeReport(report, 7, "today", "")
	if err != nil || !handled || answer.InsufficientEvidence {
		t.Fatalf("time total = %+v, %v, %v", answer, handled, err)
	}
	last := -1
	for _, key := range []string{"notion.id", "com.tinyspeck.slackmacgap", "com.apple.mail", "com.apple.terminal", "com.kagi.kagimacos"} {
		at := strings.Index(answer.Text, displayAppName(key)+" ")
		if at <= last {
			t.Fatalf("time total %q does not list %s in order of time spent", answer.Text, displayAppName(key))
		}
		last = at
	}
	for _, key := range []string{"com.apple.finder", "com.apple.notes"} {
		if strings.Contains(answer.Text, displayAppName(key)+" ") {
			t.Fatalf("time total %q names %s, one of the least used apps", answer.Text, displayAppName(key))
		}
	}
}
