package assistant

import (
	"testing"
	"time"
)

func TestTaskPassageReadsLikeASentence(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) }
	for _, test := range []struct {
		name   string
		task   TaskFacts
		header string
		body   string
	}{
		{"open", TaskFacts{Title: "Book the boiler visit", State: "open", SavedAt: at(22, 9, 10)}, "Your task, saved today 09:10", "“Book the boiler visit”\nOpen."},
		{"completed", TaskFacts{Title: "Pay", State: "completed", SavedAt: at(19, 10, 15)}, "Your task, saved Sat 19 Dec, 10:15", "“Pay”\nCompleted."},
		{"cancelled, reminder is moot", TaskFacts{Title: "Pay", State: "cancelled", SavedAt: at(21, 18, 40), ReminderAt: at(23, 9, 0), ReminderState: "scheduled"}, "Your task, saved yesterday 18:40", "“Pay”\nCancelled."},
		{"reminder", TaskFacts{Title: "Pay", State: "open", SavedAt: at(22, 9, 10), ReminderAt: at(22, 18, 0), ReminderState: "scheduled"}, "Your task, saved today 09:10", "“Pay”\nOpen, with a reminder for today 18:00."},
		{"reminder not allowed", TaskFacts{Title: "Pay", State: "open", SavedAt: at(22, 9, 10), ReminderAt: at(22, 18, 0), ReminderState: "blocked"}, "Your task, saved today 09:10", "“Pay”\nOpen. A reminder is saved for today 18:00, but notifications are not allowed."},
		{"reminder unconfirmed", TaskFacts{Title: "Pay", State: "open", SavedAt: at(22, 9, 10), ReminderAt: at(22, 18, 0), ReminderState: "needs_sync"}, "Your task, saved today 09:10", "“Pay”\nOpen. A reminder is saved for today 18:00, but it is not confirmed yet."},
		{"reminder passed", TaskFacts{Title: "Pay", State: "open", SavedAt: at(21, 9, 10), ReminderAt: at(21, 18, 0), ReminderState: "elapsed"}, "Your task, saved yesterday 09:10", "“Pay”\nOpen. The reminder time was yesterday 18:00."},
		{"daily", TaskFacts{Title: "Pills", State: "open", SavedAt: at(22, 9, 10), ReminderAt: at(23, 8, 0), Repeat: "daily", ReminderState: "scheduled"}, "Your task, saved today 09:10", "“Pills”\nOpen, with a daily reminder at 08:00."},
		{"weekly", TaskFacts{Title: "Bins", State: "open", SavedAt: at(22, 9, 10), ReminderAt: at(28, 8, 0), Repeat: "weekly", ReminderState: "scheduled"}, "Your task, saved today 09:10", "“Bins”\nOpen, with a weekly reminder on Mondays at 08:00."},
		{"history, since reopened", TaskFacts{Title: "Pay", State: "open", SavedAt: at(19, 10, 15), Event: "completed", EventAt: at(21, 18, 40)}, "Your task, saved Sat 19 Dec, 10:15", "“Pay”\nCompleted yesterday 18:40. Open again now."},
	} {
		facts := test.task
		header, body := TaskPassage(Evidence{Origin: OriginTask, Task: &facts}, now)
		if header != test.header || body != test.body {
			t.Errorf("%s: got %q %q, want %q %q", test.name, header, body, test.header, test.body)
		}
	}
}
