package assistant

import "testing"

func TestAsksWhen(t *testing.T) {
	for _, question := range []string{"when is the retest", "When's the barbecue?", "what time is the keynote", "what's the retest date",
		"what day is the plumber coming", "which day is the dinner", "wanneer komt de loodgieter", "hoe laat is de afspraak", "welke dag is het feest",
		"what's the deadline for the deck"} {
		if !AsksWhen(question) {
			t.Errorf("AsksWhen(%q) = false, want true", question)
		}
	}
	for _, question := range []string{"what did dima say about the retest", "how much time did I spend in Slack", "what's my hotel confirmation number",
		"who picks up finn", "it is too late for that"} {
		if AsksWhen(question) {
			t.Errorf("AsksWhen(%q) = true, want false", question)
		}
	}
}

func TestStatesTime(t *testing.T) {
	for _, text := range []string{
		"Heads up: the Orfit external retest is scheduled for Thursday 20 November",
		"De tandarts heeft gebeld: de afspraak is verzet naar maandag 23 november om 16:00.",
		"Dima Vermeulen  14:42", "Wed 4 Nov  Car inspection 09:30", "Due 2026-11-27", "pay before 28/11/2026",
		"Gym at 7 am tomorrow?", "We vertrekken om 18u30", "Kom je morgen langs?", "See you at 5pm", "Opening on March 3",
	} {
		if !StatesTime(text) {
			t.Errorf("StatesTime(%q) = false, want true", text)
		}
	}
	for _, text := range []string{
		"- External retest for Orfit", "Amount due: 142,37 euro", "Section 4. Running local LLMs depends on speculative decoding.",
		"Confirmation number: HX-48213", "We may march on", "13 percent change in latency", "Serves 6, ready in 30 minutes", "",
	} {
		if StatesTime(text) {
			t.Errorf("StatesTime(%q) = true, want false", text)
		}
	}
}
