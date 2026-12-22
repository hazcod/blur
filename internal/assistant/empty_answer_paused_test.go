package assistant

import (
	"testing"
	"time"
)

// A question about one thing that finds nothing says what the search found
// first. That capture is paused explains only what was seen since; it is not
// why older things are missing, and asking again after resuming would not find
// them.
func TestNothingFoundWhileCaptureIsPausedSaysBoth(t *testing.T) {
	since := time.Date(2026, 11, 16, 13, 10, 0, 0, time.UTC)
	const (
		missed = "I couldn't find that in your memory. Try naming the app, the day, or a word on screen."
		aiOff  = "I found nothing about that in what you saved. AI is off, so I matched exact words only; try a word you remember seeing, the app, or the day."
	)
	for _, kind := range []Kind{KindLookup, KindEntity} {
		plan := Plan{Kind: kind, Question: "anything about zeppelins?"}
		for _, test := range []struct {
			name string
			d    Diagnosis
			want string
		}{
			{"paused", Diagnosis{CapturePaused: true}, missed + " Capture is paused, so nothing new is being saved."},
			{"paused since", Diagnosis{CapturePaused: true, PausedSince: since}, missed + " Capture has been paused since 13:10, so nothing after that was saved."},
			{"paused with AI off", Diagnosis{CapturePaused: true, AIOff: true}, aiOff + " Capture is paused, so nothing new is being saved."},
			{"not paused", Diagnosis{}, missed},
		} {
			if got := EmptyAnswerText(plan, test.d); got != test.want {
				t.Errorf("kind %v, %s = %q, want %q", kind, test.name, got, test.want)
			}
		}
	}
	// A search inside a period says the period came up empty, then the pause.
	today := Plan{Kind: KindLookup, Question: "what did Piet say today", Scope: Scope{Label: "today", Start: since.Add(-13 * time.Hour), End: since.Add(11 * time.Hour)}}
	if got, want := EmptyAnswerText(today, Diagnosis{CapturePaused: true}), "Nothing captured today yet. Capture is paused, so nothing new is being saved."; got != want {
		t.Errorf("lookup in a period while paused = %q, want %q", got, want)
	}
	// A recap of a period keeps the direct reason: pausing is why it is empty.
	recap := Plan{Kind: KindRecap, Question: "what did I do today"}
	if got, want := EmptyAnswerText(recap, Diagnosis{CapturePaused: true}), "Capture is paused, so nothing new has been saved. Resume capture and ask again."; got != want {
		t.Errorf("recap while paused = %q, want %q", got, want)
	}
}

func TestWindowLabelDropsTheAppNameAWindowAppends(t *testing.T) {
	for _, test := range []struct{ title, app, want string }{
		{"#lantern – Fernway Studio – Slack", "Slack", "#lantern – Fernway Studio"},
		{"Quote for the second tablet stand", "Mail", "Quote for the second tablet stand"},
		{"Slack", "Slack", ""},
		{"", "Mail", ""},
	} {
		if got := WindowLabel(test.title, test.app); got != test.want {
			t.Errorf("WindowLabel(%q, %q) = %q, want %q", test.title, test.app, got, test.want)
		}
	}
}
