package assistant

import (
	"strings"
	"time"
)

// TaskFacts is the structured form of a saved task's evidence.
type TaskFacts struct {
	Title, State string // State is open, completed or cancelled
	SavedAt      time.Time
	// Event is the state change a history question asked about, at EventAt.
	Event   string
	EventAt time.Time
	// Repeat is empty, daily or weekly. ReminderAt is the next or only time.
	ReminderAt time.Time
	Repeat     string
	// ReminderState is how far the reminder got with the system.
	ReminderState string
}

// TaskPassage is a saved task as a person reads it: where it is from, then its
// title and state in plain words. The evidence text stays the contract models
// read. now carries the person's time zone.
func TaskPassage(item Evidence, now time.Time) (header, body string) {
	task := item.Task
	if task == nil {
		return "", "“" + item.Text + "”"
	}
	header = "Your task"
	if !task.SavedAt.IsZero() {
		header += ", saved " + passageTime(task.SavedAt, now)
	}
	return header, "“" + task.Title + "”\n" + taskStateCopy(*task, now)
}

func taskStateCopy(task TaskFacts, now time.Time) string {
	state := capitalized(task.State)
	if task.Event != "" && !task.EventAt.IsZero() {
		line := capitalized(task.Event) + " " + passageTime(task.EventAt, now) + "."
		switch {
		case task.Event == task.State:
			return line
		case task.State == "open":
			return line + " Open again now."
		}
		return line + " " + state + " now."
	}
	// A reminder on a finished task no longer matters to the person.
	if task.State != "open" || task.ReminderAt.IsZero() {
		return state + "."
	}
	if task.Repeat != "" {
		line := state + ", with a " + task.Repeat + " reminder"
		if task.Repeat == "weekly" {
			line += " on " + task.ReminderAt.Weekday().String() + "s"
		}
		line += " at " + task.ReminderAt.Format("15:04")
		switch task.ReminderState {
		case "scheduled", "delivered":
			return line + "."
		case "blocked":
			return line + ", but notifications are not allowed."
		}
		return line + ", not confirmed yet."
	}
	at := passageTime(task.ReminderAt, now)
	if task.ReminderAt.In(now.Location()).Format(time.DateOnly) == now.AddDate(0, 0, 1).Format(time.DateOnly) {
		at = "tomorrow " + task.ReminderAt.In(now.Location()).Format("15:04")
	}
	switch task.ReminderState {
	case "scheduled":
		return state + ", with a reminder for " + at + "."
	case "delivered":
		return state + ". The reminder for " + at + " was shown."
	case "elapsed":
		return state + ". The reminder time was " + at + "."
	case "blocked":
		return state + ". A reminder is saved for " + at + ", but notifications are not allowed."
	}
	return state + ". A reminder is saved for " + at + ", but it is not confirmed yet."
}

func capitalized(word string) string {
	if word == "" {
		return ""
	}
	return strings.ToUpper(word[:1]) + word[1:]
}
