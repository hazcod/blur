package client

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/intent"
)

// entryScenario is one line typed into the quick panel with no model set up:
// the deterministic route decides whether it is a question, a note, a task or
// a reminder. A wrong route is costly both ways: a question saved as a note is
// never answered, and a note treated as a question is never saved.
type entryScenario struct {
	input string
	kind  intent.Kind
	// text is the note body, the task title or the reminder title; empty
	// skips the check.
	text string
	// due is the reminder time as local "2006-01-02 15:04"; empty skips it.
	due string
	// missing is the detail a reminder draft still needs, such as "time".
	missing string
	// knownGap marks a confirmed, currently failing route; gapProblem must
	// appear in its problems so the gap cannot hide a different failure.
	knownGap, gapProblem string
}

func entryScenarios() []entryScenario {
	return []entryScenario{
		// Questions, in English and Dutch.
		{input: "what did dima say about the retest", kind: intent.Ask},
		{input: "give me a summary of yesterday", kind: intent.Ask},
		{input: "Give me a recap of my work today", kind: intent.Ask},
		{input: "wat heb ik vandaag gedaan", kind: intent.Ask},
		{input: "wat zei dima over de retest", kind: intent.Ask},
		{input: "wanneer is de retest", kind: intent.Ask},
		{input: "wanneer is de afspraak bij de tandarts", kind: intent.Ask},
		{input: "wie is dima", kind: intent.Ask},
		{input: "hoeveel is mijn energiefactuur", kind: intent.Ask},
		// Reading the task list.
		{input: "what reminders do I have", kind: intent.TaskInspect},
		{input: "what do I have to do today", kind: intent.TaskInspect},
		{input: "what's due this week", kind: intent.TaskInspect},
		// Notes.
		{input: "note: gate code is 4821", kind: intent.Note, text: "gate code is 4821"},
		{input: "the door code is 4821", kind: intent.Note, text: "the door code is 4821"},
		{input: "new note meeting with bart went well, he wants a quote by friday", kind: intent.Note, text: "meeting with bart went well, he wants a quote by friday"},
		{input: "notitie: de code van de poort is 4821", kind: intent.Note, text: "de code van de poort is 4821"},
		{input: "remember that the Orfit contact is Lien", kind: intent.Fact},
		// Tasks.
		{input: "task: renew passport", kind: intent.Task, text: "renew passport"},
		{input: "buy milk", kind: intent.Task, text: "buy milk"},
		{input: "call the plumber", kind: intent.Task, text: "call the plumber"},
		{input: "add milk to my todo list", kind: intent.Task, text: "milk"},
		{input: "todo call the dentist", kind: intent.Task, text: "call the dentist"},
		{input: "add renew VPN certificate to my tasks", kind: intent.Task, text: "renew VPN certificate"},
		// Reminders. The corpus clock is Monday 16 November 2026, 15:30.
		{input: "remind me in 20 minutes to stretch", kind: intent.Reminder, text: "stretch", due: "2026-11-16 15:50"},
		{input: "remind me on friday to send the deck", kind: intent.Reminder, text: "send the deck", due: "2026-11-20 09:00"},
		{input: "remind me to call the dentist tomorrow at 10", kind: intent.Reminder, text: "call the dentist", due: "2026-11-17 10:00"},
		{input: "remind me to call mom", kind: intent.Reminder, text: "call mom", missing: "time"},
		{input: "i need to send chloe the template by wednesday", kind: intent.Reminder, text: "send chloe the template", due: "2026-11-18 09:00"},
		{input: "don't forget to buy flowers on friday", kind: intent.Reminder, text: "buy flowers", due: "2026-11-20 09:00"},
		{input: "herinner me morgen om 9 uur aan de tandarts", kind: intent.Reminder, text: "tandarts", due: "2026-11-17 09:00"},
		{input: "remind me to turn the heating on tomorrow", kind: intent.Reminder, text: "turn the heating on", due: "2026-11-17 09:00"},
		{input: "remind me to turn the heating on friday", kind: intent.Reminder, text: "turn the heating", due: "2026-11-20 09:00"},
		{input: "remind me in half an hour to call mama", kind: intent.Reminder, text: "call mama", due: "2026-11-16 16:00"},
		{input: "remind me to call mama in half an hour", kind: intent.Reminder, text: "call mama", due: "2026-11-16 16:00"},
		{input: "remind me in an hour to call mama", kind: intent.Reminder, text: "call mama", due: "2026-11-16 16:30"},
		{input: "remind me in a quarter of an hour to call mama", kind: intent.Reminder, text: "call mama", due: "2026-11-16 15:45"},
		{input: "remind me in 15 minutes to call mama", kind: intent.Reminder, text: "call mama", due: "2026-11-16 15:45"},
		{input: "remind me in an hour and a half to call mama", kind: intent.Reminder, text: "call mama", due: "2026-11-16 17:00"},
		{input: "herinner me over een half uur aan de was", kind: intent.Reminder, text: "de was", due: "2026-11-16 16:00"},
		{input: "herinner me over een uur aan de was", kind: intent.Reminder, text: "de was", due: "2026-11-16 16:30"},
		{input: "herinner me over 10 minuten aan de was", kind: intent.Reminder, text: "de was", due: "2026-11-16 15:40"},
		{input: "herinner me over een kwartier aan de was", kind: intent.Reminder, text: "de was", due: "2026-11-16 15:45"},
		// Task creation in everyday words.
		{input: "add a task to book the dentist", kind: intent.Task, text: "book the dentist"},
		{input: "add a task: to-do list review", kind: intent.Task, text: "to-do list review"},
		{input: "zet melk op mijn takenlijst", kind: intent.Task, text: "melk"},
		{input: "zet melk op mijn todo lijst", kind: intent.Task, text: "melk"},
		{input: "zet melk op mijn to-do lijst", kind: intent.Task, text: "melk"},
		{input: "Zet melk op de takenlijst.", kind: intent.Task, text: "melk"},
		{input: "put milk on my task list", kind: intent.Task, text: "milk"},
		{input: "put milk on my tasks", kind: intent.Task, text: "milk"},
		{input: "vergeet niet de vuilbakken buiten te zetten", kind: intent.Task, text: "de vuilbakken buiten te zetten"},
		{input: "don't forget to put the bins out", kind: intent.Task, text: "put the bins out"},
		// A delay said as a phrase counts as a time in a commitment too.
		{input: "i need to call mama in half an hour", kind: intent.Reminder, text: "call mama", due: "2026-11-16 16:00"},
		{input: "don't forget to call mama in a quarter of an hour", kind: intent.Reminder, text: "call mama", due: "2026-11-16 15:45"},
		// A timed "vergeet niet" is a reminder, as "herinner me" with a time is.
		{input: "vergeet niet om 18:00 de vuilbakken buiten te zetten", kind: intent.Reminder, text: "de vuilbakken buiten te zetten", due: "2026-11-16 18:00"},
		{input: "vergeet niet morgen de tandarts te bellen", kind: intent.Reminder, text: "de tandarts te bellen", due: "2026-11-17 09:00"},
		{input: "Vergeet niet om morgen om 8 uur de vuilbakken buiten te zetten.", kind: intent.Reminder, text: "de vuilbakken buiten te zetten", due: "2026-11-17 08:00"},
		{input: "vergeet niet dat de poort dicht is", kind: intent.Note},
		// Asking about a task stays a question.
		{input: "what did I forget to do", kind: intent.Ask},
		{input: "did I put milk on my task list", kind: intent.Ask},
		{input: "wat staat er op mijn takenlijst", kind: intent.Ask},
	}
}

func TestEntryRoutingScenario(t *testing.T) {
	corpus := newScenarioCorpus(t)
	ctx := context.Background()
	for _, s := range entryScenarios() {
		t.Run(s.input, func(t *testing.T) {
			var problems []string
			resolved, err := corpus.client.ResolveEntry(ctx, s.input, EntryState{}, "Europe/Brussels")
			got := "error"
			if err != nil {
				problems = append(problems, "error: "+err.Error())
			} else {
				text, due, missing := resolved.Action.Text, "", ""
				if resolved.Draft != nil {
					text, missing = resolved.Draft.Title, resolved.Draft.Missing
					if resolved.Draft.Reminder != nil {
						due = resolved.Draft.Reminder.DueAt.In(corpus.loc).Format(scenarioTimeLayout)
					}
				}
				got = fmt.Sprintf("kind=%s text=%q due=%q missing=%q", resolved.Action.Kind, text, due, missing)
				if resolved.Action.Kind != s.kind {
					problems = append(problems, fmt.Sprintf("routed as %s, want %s", resolved.Action.Kind, s.kind))
				}
				if s.text != "" && text != s.text {
					problems = append(problems, fmt.Sprintf("text %q, want %q", text, s.text))
				}
				if s.due != "" && due != s.due {
					problems = append(problems, fmt.Sprintf("due %q, want %q", due, s.due))
				}
				if missing != s.missing {
					problems = append(problems, fmt.Sprintf("missing %q, want %q", missing, s.missing))
				}
			}
			joined := strings.Join(problems, "; ")
			gap := s.knownGap != ""
			t.Logf("ENTRY %q: %s", s.input, got)
			switch {
			case len(problems) > 0 && gap && strings.Contains(joined, s.gapProblem):
				t.Logf("ENTRY %q: KNOWN-GAP (%s): %s", s.input, s.knownGap, joined)
			case len(problems) > 0 && gap:
				t.Errorf("entry %q is a knownGap but broke differently: expected problem containing %q, observed %q", s.input, s.gapProblem, joined)
			case len(problems) > 0:
				t.Errorf("entry %q: %s", s.input, joined)
			case gap:
				t.Errorf("entry %q now routes correctly, remove knownGap (%s)", s.input, s.knownGap)
			}
		})
	}
}
