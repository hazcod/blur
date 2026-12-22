package client

import (
	"context"
	"fmt"
	"slices"

	"github.com/hazcod/blur/internal/assistant"
)

// Questions the way people actually type them: lowercase names, plurals,
// "my doctor's appointment", Dutch, and everyday content next to work
// content. Each scenario checks one thing, so a knownGap names one cause.

// findingScenarios check that Blur finds the right saved source.
func findingScenarios() []recallScenario {
	return []recallScenario{
		{name: "finn-pickup", question: "who picks up finn on wednesday", lead: "wa-lotte-plumber", mustNotCite: []string{"wa-mama-dinner"}},
		{name: "doctor-appointment", question: "when is my doctor's appointment", mustCite: []string{"safari-doctor"}},
		{name: "parcel-arrival", question: "when will my parcel arrive", mustCite: []string{"safari-parcel"}},
		{name: "mama-message", question: "did mama message me", lead: "wa-mama-dinner", mustNotCite: []string{"slack-*"}},
		{name: "lotte-plumber", question: "what did lotte say about the plumber", lead: "wa-lotte-plumber", mustNotCite: []string{"wa-mama-dinner"}},
		// A person's message answers what they said; the user's own task about
		// the same thing follows it.
		{name: "said-before-task", question: "what did Lotte say about the plumber visit", custom: saidBeforeTask},
		{name: "lotte-talk", question: "what did I talk about with lotte", mustCite: []string{"wa-lotte-*"}, minCite: 2, mustNotCite: []string{"wa-mama-dinner"}},
		{name: "dentist-dutch", question: "wanneer is de afspraak bij de tandarts", mustCite: []string{"wa-lotte-nl"}},
		{name: "dima-retest-casual", question: "what did dima say about the retest", lead: "slack-dima-retest", mustNotCite: []string{"slack-samira-*"}},
		{name: "promise-dima", question: "what did I promise dima", lead: "slack-dima-*", mustNotCite: []string{"slack-samira-*"}},
		{name: "samira-change", question: "what did samira want me to change", mustCite: []string{"slack-samira-*"}, minCite: 1, mustNotCite: []string{"slack-dima-*", "orion-article"}},
		{name: "chloe-need", question: "what does chloe need from me", mustCite: []string{"mail-chloe"}, mustNotCite: []string{"orion-article"}},
		{name: "invoices-plural", question: "anything about invoices?", mustCite: []string{"mail-inbox"}},
		{name: "vpn-expire", question: "when does my vpn certificate expire", mustCite: []string{"mail-inbox"}},
		{name: "pdfs-opened", question: "which pdfs did I open", mustCite: []string{"preview-programme", "preview-school", "preview-resume"}, minCite: 2},
		{name: "youssef-background", question: "what's youssef's background", mustCite: []string{"preview-resume"}},
		{name: "pentest-goals", question: "what are the goals in the pentest plan", mustCite: []string{"notion-pentest-plan"}},
	}
}

// readingScenarios check the answer a person reads when no model is set up:
// the lines that decide the question, without the window's menus and sidebars.
func readingScenarios() []recallScenario {
	return []recallScenario{
		{name: "grandma-dinner", question: "when is grandma's birthday dinner", mustCite: []string{"wa-mama-dinner"},
			answerHas: []string{"Saturday 21 November at 18:30", "WhatsApp, Mama", "11 Nov"}, answerLacks: []string{"Search or start a new chat", "Archived", "Voetbal ouders U9"}},
		{name: "mama-bring", question: "what did mama ask me to bring", mustCite: []string{"wa-mama-dinner"},
			answerHas: []string{"Can you bring the dessert?"}, answerLacks: []string{"Search or start a new chat"}},
		{name: "plumber-when", question: "when does the plumber come", mustCite: []string{"wa-lotte-plumber"},
			answerHas: []string{"Tuesday between 8 and 10"}, answerLacks: []string{"Starred", "Jeroen Maes"}},
		{name: "energy-bill", question: "how much is my energy bill", mustCite: []string{"mail-energy"},
			answerHas: []string{"Amount due: 142,37 euro"}, answerLacks: []string{"File Edit View"}},
		{name: "energy-bill-due", question: "when do I have to pay the energy bill", mustCite: []string{"mail-energy"},
			answerHas: []string{"Please pay before 28 November 2026"}, answerLacks: []string{"File Edit View", "Reply  Reply All"}},
		{name: "tiramisu-mascarpone", question: "how much mascarpone do I need for the tiramisu", mustCite: []string{"safari-recipe"},
			answerHas: []string{"500 g mascarpone"}},
		{name: "hotel-confirmation", question: "what's my hotel confirmation number", mustCite: []string{"safari-hotel"},
			answerHas: []string{"Confirmation number: HX-48213"}},
		{name: "hotel-checkin", question: "when do we check in at the hotel", mustCite: []string{"safari-hotel"},
			answerHas: []string{"Check-in: Friday 4 December 2026 from 15:00"}},
		{name: "shopping-list", question: "what's on my shopping list", mustCite: []string{"notes-shopping"},
			answerHas: []string{"milk", "dishwasher tablets"}, answerLacks: []string{"File Edit Format View"}},
		{name: "parent-teacher", question: "when is the parent teacher meeting", mustCite: []string{"preview-school"},
			answerHas: []string{"Thursday 26 November at 19:00"}, answerLacks: []string{"File Edit View Go Tools"}},
		{name: "dima-retest-readable", question: "what did Dima say about the pentest retest?", mustCite: []string{"slack-dima-retest"},
			answerHas: []string{"the Orfit external retest is scheduled for Thursday 20 November", "Slack, Dima Vermeulen"}, answerLacks: []string{"Direct messages", "# general", "File Edit View"}},
		{name: "venice-key-readable", question: "where is the API key for venice stored again?", mustCite: []string{"terminal-venice"},
			answerHas: []string{"op://Infra/venice/api-key"}, answerLacks: []string{"fix flaky test 12"}},
		{name: "thermal-limits", question: "what did the article say about thermal limits", mustCite: []string{"orion-article"},
			answerHas: []string{"depends on thermal limits"}},
		{name: "article-conclusion", question: "what was the conclusion of the article about local LLMs", mustCite: []string{"orion-article"},
			answerHas: []string{"Local LLMs are now practical for private work"}},
		// The question names the document; what it says is the rest of the page.
		{name: "school-letter-says", question: "what does the school letter say", mustCite: []string{"preview-school"},
			answerHas: []string{"Thursday 26 November at 19:00"}},
		{name: "hotel-cost", question: "how much was the hotel", mustCite: []string{"safari-hotel"},
			answerHas: []string{"Total: 318 euro"}, answerLacks: []string{"Rooms  Wellness"}},
		{name: "retest-date", question: "what's the retest date", lead: "slack-dima-retest",
			answerHas: []string{"Thursday 20 November"}},
		{name: "nothing-found", question: "what did I discuss with Marco?", insufficient: true, mustNotCite: []string{"any"},
			answerLacks: []string{"bounded memory search"}},
	}
}

// timeScenarios check how a question's time words scope and order the answer.
func timeScenarios() []recallScenario {
	return []recallScenario{
		{name: "friday", question: "what did I do on friday", mustCite: []string{"slack-samira-1", "safari-doctor", "wa-lotte-nl", "safari-hotel"}, minCite: 2, mustNotCite: []string{"orion-article", "slack-dima-*"}},
		// Saturday has nine captures and Sunday seven; a recap of both days shows
		// each of them, not mostly the newer one.
		{name: "weekend", question: "summarize my weekend", minCite: 2,
			mustCite: []string{"mail-inbox", "mail-chloe", "slack-samira-2", "slack-dima-1", "preview-resume", "safari-parcel", "slack-dima-2", "notes-shopping", "safari-recipe",
				"okta-login", "finder-downloads", "slack-samira-3", "teams-idelux", "slack-dima-retest", "preview-programme", "slack-samira-4"},
			mustNotCite: []string{"orion-article", "notion-pentest-plan", "voice-youssef", "slack-samira-1", "safari-doctor"},
			answerHas:   []string{"dishwasher tablets", "retest is scheduled"}},
		{name: "around-two-yesterday", question: "what was I doing around 2pm yesterday", mustCite: []string{"teams-idelux", "slack-dima-retest"}, minCite: 1,
			mustNotCite: []string{"finder-downloads", "slack-samira-3", "orion-article"}},
		{name: "samira-latest", question: "what was the last thing samira asked me", lead: "slack-samira-4"},
		// Terminal was not used today. The answer is the last day it was used,
		// and it says which day that was.
		{name: "terminal-last-used", question: "what did I work on in the terminal", mustCite: []string{"terminal-venice"},
			mustNotCite: []string{"notion-*", "orion-article", "voice-youssef", "slack-*", "terminal-sync-2"},
			answerHas:   []string{"Nothing saved from Terminal today", "Thursday 12 November"}},
		{name: "terminal-activity", question: "show me my terminal activity", mustCite: []string{"terminal-venice"}, mustNotCite: []string{"slack-*"}},
		{name: "apps-today", question: "which apps did I use today", answerHas: []string{"Orion", "Notion"}, answerLacks: []string{"Saved passages"}},
	}
}

// precisionScenarios check that matching a word in another spelling does not
// bring in a different person or a different word.
func precisionScenarios() []recallScenario {
	return []recallScenario{
		{name: "mark-said", question: "what did mark say", lead: "wa-mark-bbq", mustNotCite: []string{"mail-digest", "wa-jen-gym", "wa-jens-car"}},
		{name: "mark-barbecue", question: "when is the barbecue with mark", mustCite: []string{"wa-mark-bbq"}, mustNotCite: []string{"mail-digest"},
			answerHas: []string{"Sunday 29 November"}},
		{name: "jens-said", question: "what did jens say", lead: "wa-jens-car", mustNotCite: []string{"wa-jen-gym"}},
		{name: "jen-said", question: "what did jen say", lead: "wa-jen-gym", mustNotCite: []string{"wa-jens-car"}},
		{name: "wedding-when", question: "when is the wedding", mustCite: []string{"safari-wedding"}, mustNotCite: []string{"calendar-week"},
			answerHas: []string{"Saturday 12 June 2027"}},
		{name: "car-ready", question: "when is the car ready", lead: "wa-jens-car"},
		// No saved source says "cans" or "news". "can" and "new" are other
		// words, not other spellings.
		{name: "cans-none", question: "what about the cans", insufficient: true, generalWithModel: true, mustNotCite: []string{"any"},
			answerHas: []string{"find that in your saved memory", "Settings"}},
		{name: "news-none", question: "any news?", insufficient: true, generalWithModel: true, mustNotCite: []string{"any"},
			answerHas: []string{"find that in your saved memory"}},
		// A day in a question is as often part of what was said as when it was
		// seen. Nothing about dinner was on screen last Saturday or yesterday:
		// the answer is the message about the dinner, and it says that it is
		// not from that day. It is never the unrelated pages of that day.
		{name: "dinner-on-saturday", question: "what about dinner on saturday", lead: "wa-mama-dinner",
			mustNotCite: []string{"safari-recipe", "notes-shopping", "slack-*"},
			answerHas:   []string{"Nothing saved on Saturday 14 November matches", "from any time"}},
		{name: "dinner-yesterday", question: "anything about dinner yesterday?", lead: "wa-mama-dinner",
			mustNotCite: []string{"slack-*", "teams-idelux", "finder-downloads"},
			answerHas:   []string{"Nothing saved yesterday matches", "from any time"}},
		// A day that does hold a match is honoured, and says nothing extra.
		{name: "retest-yesterday", question: "what about the retest yesterday", lead: "slack-dima-retest",
			answerLacks: []string{"from any time"}},
		// "Anything about" asks what the person has, and so does naming one of
		// their apps. Neither is a question for a model's general knowledge.
		{name: "anything-retest-slack", question: "anything about the retest in slack", lead: "slack-dima-retest"},
		{name: "anything-orfit-retest", question: "is there anything about the orfit retest", mustCite: []string{"slack-dima-retest"}},
		{name: "retest-scope-slack", question: "retest scope from dima in slack", lead: "slack-dima-retest"},
		{name: "iets-over-retest", question: "is er iets over de retest", mustCite: []string{"slack-dima-retest"}, mustNotCite: []string{"slack-dima-2"}},
		{name: "anything-crown-slack", question: "anything about the crown in slack", insufficient: true, generalWithModel: true, mustNotCite: []string{"any"},
			answerHas: []string{"find that in your saved memory"}},
		// A question about what the person did on a day stays on that day: the
		// retest came up on Sunday, and that is not an answer about Friday.
		{name: "retest-we-friday", question: "what did we decide about the retest on friday",
			mustNotCite: []string{"slack-dima-retest"}, answerLacks: []string{"from any time"}},
	}
}

// saidBeforeTask saves a task that matches the same words as Lotte's message,
// asks what Lotte said, and removes the task again.
func saidBeforeTask(ctx context.Context, c *scenarioCorpus) scenarioOutcome {
	created, err := c.client.CreateTask(ctx, "Plan the plumber visit with Lotte", nil)
	if err != nil {
		return scenarioOutcome{err: err}
	}
	defer func() { _ = c.client.DeleteTask(ctx, created.Item.ID, created.Item.Revision) }()
	result, err := c.ask(ctx, modeNoModel, "what did Lotte say about the plumber visit", nil)
	if err != nil {
		return scenarioOutcome{err: err}
	}
	out := scenarioOutcome{cited: c.citedLabels(result), answer: result.Answer.Text, insufficient: result.Answer.InsufficientEvidence}
	message, task := -1, -1
	for i, source := range result.Sources {
		if source.Origin == assistant.OriginTask {
			task = i
		} else if message < 0 && slices.Contains(c.evidenceLabels(source.SourceID, source.Text, false), "wa-lotte-plumber") {
			message = i
		}
	}
	if task < 0 || message < 0 || message > task {
		out.notes = append(out.notes, fmt.Sprintf("message at %d, task at %d, want the message first", message, task))
	}
	return out
}
