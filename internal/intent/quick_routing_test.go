package intent

import "testing"

func TestDutchQuestionPrefix(t *testing.T) {
	for input, want := range map[string]bool{
		"wat zei dima over de retest":            true,
		"wanneer is de retest":                   true,
		"wanneer is de afspraak bij de tandarts": true,
		"wie is dima":                            true,
		"waar staat de auto":                     true,
		"waarom moet dat":                        true,
		"hoe laat begint de meeting":             true,
		"hoe gaat het met de verhuis":            true,
		"hoeveel is mijn energiefactuur":         true,
		"hoeveel dagen heb ik nog":               true,
		"welke code heeft de poort":              true,
		"welk nummer is van dima":                true,
		"Wat heb ik gisteren gedaan":             true,
		"wat een dag":                            false,
		"wat een feest was dat":                  false,
		"welk een ramp":                          false,
		"hoe dan ook ga ik morgen":               false,
		"wie weet komt het goed":                 false,
		"wat ik moet doen staat in de mail":      false,
		"waar gebeurd verhaal gelezen":           false,
		"wanneer het regent neem ik de bus":      false,
		"de code is 4821":                        false,
		"watermeter staat in de kelder":          false,
		"hoeveelheid is aangepast":               false,
		"waarschijnlijk is de retest op vrijdag": false,
	} {
		if got := QuestionPrefix(input); got != want {
			t.Errorf("QuestionPrefix(%q) = %v, want %v", input, got, want)
		}
	}
}

func TestSpokenNotePrefixes(t *testing.T) {
	for input, want := range map[string]string{
		"new note meeting with bart went well":   "meeting with bart went well",
		"New note: call Bart":                    "call Bart",
		"new note about the gate":                "the gate",
		"add a note: gate code is 4821":          "gate code is 4821",
		"notitie: de code van de poort is 4821":  "de code van de poort is 4821",
		"nieuwe notitie de poort is stuk":        "de poort is stuk",
		"Nieuwe notitie: de poort is stuk":       "de poort is stuk",
		"notitie van gisteren is kwijt":          "",
		"add a note to the Chloe document later": "",
	} {
		got, ok := NoteRequest(input)
		if ok != (want != "") || ok && got != want {
			t.Errorf("NoteRequest(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
}

func TestForgetAndDeadlinePhrasing(t *testing.T) {
	for _, tc := range []struct{ input, title, when string }{
		{"don't forget to buy flowers on friday", "buy flowers", "on friday"},
		{"Don’t forget to buy flowers on friday", "buy flowers", "on friday"},
		{"do not forget to buy flowers tomorrow", "buy flowers", "tomorrow"},
		{"don't let me forget to call Mom tomorrow", "call Mom", "tomorrow"},
		{"i need to send chloe the template by wednesday", "send chloe the template", "wednesday"},
		{"i need to finish the report before friday", "finish the report", "friday"},
		{"i need to work on the deck until friday", "work on the deck", "friday"},
		{"send chloe the template by wednesday", "send chloe the template", "wednesday"},
		{"i need to drop by tomorrow", "drop by", "tomorrow"},
		{"i need to turn the heating on tonight", "turn the heating on", "tonight"},
	} {
		got, ok := PersonalReminder(tc.input)
		if !ok || got.Text != tc.title || got.When != tc.when {
			t.Errorf("PersonalReminder(%q) = %+v, %v; want %q at %q", tc.input, got, ok, tc.title, tc.when)
		}
	}
	for input, want := range map[string]string{"don't forget to buy flowers": "buy flowers", "do not forget to call Mom!": "call Mom"} {
		got, ok := PersonalTask(input)
		if !ok || got.Text != want {
			t.Errorf("PersonalTask(%q) = %+v, %v; want %q", input, got, ok, want)
		}
		if !taskAuthority(input, got.Text) {
			t.Errorf("taskAuthority(%q) rejects the local title", input)
		}
	}
	for _, input := range []string{"don't forget to not buy flowers on friday", "don't forget the flowers", "don't buy flowers on friday", "i didn't forget to buy flowers on friday"} {
		if got, ok := PersonalReminder(input); ok {
			t.Errorf("PersonalReminder(%q) = %+v, want none", input, got)
		}
		if got, ok := PersonalTask(input); ok {
			t.Errorf("PersonalTask(%q) = %+v, want none", input, got)
		}
	}
}

func TestRequestForAnswerIsNotAnAction(t *testing.T) {
	for _, input := range []string{"Give me a recap of my work today", "show me my notes tomorrow", "tell me what happened today", "can you give me a recap of my work today", "give me a summary of the retest", "recap today", "summary today", "today: recap"} {
		if got, ok := PersonalReminder(input); ok {
			t.Errorf("PersonalReminder(%q) = %+v, want none", input, got)
		}
		if got, ok := PersonalTask(input); ok {
			t.Errorf("PersonalTask(%q) = %+v, want none", input, got)
		}
	}
	if _, ok := PersonalReminder("give Dima the keys tomorrow"); !ok {
		t.Error("an action for someone else stays a reminder")
	}
}

func TestDueTaskListRequest(t *testing.T) {
	for input, window := range map[string]string{"what's due this week": "this week", "what is due today?": "today", "whats due tomorrow": "tomorrow", "anything due next week": "next week", "what's overdue": ""} {
		got, ok := TaskListRequest(input)
		if !ok || !got.Generic || !got.RemindersOnly || got.Window != window {
			t.Errorf("TaskListRequest(%q) = %+v, %v", input, got, ok)
		}
	}
	for _, input := range []string{"what's due for the Orfit project", "what is due diligence"} {
		if got, ok := TaskListRequest(input); ok {
			t.Errorf("TaskListRequest(%q) = %+v, want none", input, got)
		}
	}
}
