package client

import (
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
)

func TestAppListAnswerIsPlainAndMostUsedFirst(t *testing.T) {
	report := activity.ReportResult{Apps: []activity.Bucket{
		{Key: "com.kagi.kagimacos", Duration: int64(12 * time.Minute)},
		{Key: "notion.id", Duration: int64(25 * time.Minute)},
	}}
	for label, want := range map[string]string{
		"today":                  "Today you used Notion (25m), Orion (12m).",
		"last weekend":           "Last weekend you used Notion (25m), Orion (12m).",
		"on Friday":              "On Friday you used Notion (25m), Orion (12m).",
		"8 November 2026":        "On 8 November 2026 you used Notion (25m), Orion (12m).",
		"last 7 days":            "In the last 7 days you used Notion (25m), Orion (12m).",
		"around 14:00 yesterday": "Around 14:00 yesterday you used Notion (25m), Orion (12m).",
	} {
		answer, handled, err := directAppList(report, label)
		if err != nil || !handled || answer.Text != want || answer.InsufficientEvidence {
			t.Errorf("directAppList(%q) = %q, %v, %v, want %q", label, answer.Text, handled, err, want)
		}
	}
	answer, handled, err := directAppList(activity.ReportResult{}, "yesterday")
	if err != nil || !handled || !answer.InsufficientEvidence || answer.Text != "No tracked app activity is saved yesterday." {
		t.Fatalf("empty app list = %+v, %v, %v", answer, handled, err)
	}
}
