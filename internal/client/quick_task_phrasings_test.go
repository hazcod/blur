package client

import "testing"

func TestEverydayTaskPhrasings(t *testing.T) {
	for input, want := range map[string]string{
		"add a task to book the dentist":            "book the dentist",
		"add a task: to-do list review":             "to-do list review",
		"zet melk en brood op onze todolijst":       "melk en brood",
		"Vergeet niet om de planten water te geven": "de planten water te geven",
	} {
		if kind, text := classifyQuickInput(input); kind != quickInputTask || text != want {
			t.Errorf("classifyQuickInput(%q) = %v, %q; want task %q", input, kind, text, want)
		}
	}
	for _, input := range []string{"zet de wekker op 7 uur", "vergeet niet dat de poort dicht is", "vergeet niet morgen te bellen", "did I put milk on my task list"} {
		if kind, _ := classifyQuickInput(input); kind == quickInputTask {
			t.Errorf("classifyQuickInput(%q) created a task", input)
		}
	}
}
