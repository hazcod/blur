package client

// Questions the way people actually type them: lowercase names, plurals,
// "my doctor's appointment", Dutch, and everyday content next to work
// content. Each scenario checks one thing, so a knownGap names one cause.

// findingScenarios check that Blur finds the right saved source.
func findingScenarios() []recallScenario {
	return []recallScenario{
		{name: "finn-pickup", knownGap: "finding: \"picks\" does not match \"pick\"", gapProblem: "leads with \"wa-mama-dinner\"", question: "who picks up finn on wednesday", lead: "wa-lotte-plumber", mustNotCite: []string{"wa-mama-dinner"}},
		{name: "doctor-appointment", knownGap: "finding: \"my doctor's appointment\" is treated as a person without that detail", gapProblem: "insufficient=true", question: "when is my doctor's appointment", mustCite: []string{"safari-doctor"}},
		{name: "parcel-arrival", knownGap: "finding: \"will\" and \"arrive\" are required words", gapProblem: "insufficient=true", question: "when will my parcel arrive", mustCite: []string{"safari-parcel"}},
		{name: "mama-message", knownGap: "finding: \"message\" matches the input box of every chat window", gapProblem: "leads with \"wa-lotte-nl\"", question: "did mama message me", lead: "wa-mama-dinner", mustNotCite: []string{"slack-*"}},
		{name: "lotte-plumber", knownGap: "finding: the chat list names every contact in every chat window", gapProblem: "cited forbidden wa-mama-dinner", gapModes: []scenarioMode{modeNoModel}, question: "what did lotte say about the plumber", lead: "wa-lotte-plumber", mustNotCite: []string{"wa-mama-dinner"}},
		{name: "lotte-talk", knownGap: "finding: the chat list names every contact in every chat window", gapProblem: "cited forbidden wa-mama-dinner", gapModes: []scenarioMode{modeNoModel}, question: "what did I talk about with lotte", mustCite: []string{"wa-lotte-*"}, minCite: 2, mustNotCite: []string{"wa-mama-dinner"}},
		{name: "dentist-dutch", knownGap: "finding: a Dutch question is not recognised as a question about memory", gapProblem: "ask unavailable", gapProblemByMode: map[scenarioMode]string{modeFakeGen: "cited 0 of required 1"}, question: "wanneer is de afspraak bij de tandarts", mustCite: []string{"wa-lotte-nl"}},
		{name: "dima-retest-casual", knownGap: "finding: the sidebar names every contact in every chat window", gapProblem: "cited forbidden slack-samira-4", question: "what did dima say about the retest", lead: "slack-dima-retest", mustNotCite: []string{"slack-samira-*"}},
		{name: "promise-dima", knownGap: "finding: the sidebar names every contact in every chat window", gapProblem: "leads with \"slack-samira-4\"", question: "what did I promise dima", lead: "slack-dima-*", mustNotCite: []string{"slack-samira-*"}},
		{name: "samira-change", knownGap: "finding: \"want\" and \"change\" are required words", gapProblem: "insufficient=true", question: "what did samira want me to change", mustCite: []string{"slack-samira-*"}, minCite: 1, mustNotCite: []string{"slack-dima-*", "orion-article"}},
		{name: "chloe-need", knownGap: "finding: \"need\" is a required word", gapProblem: "cited forbidden orion-article", question: "what does chloe need from me", mustCite: []string{"mail-chloe"}, mustNotCite: []string{"orion-article"}},
		{name: "invoices-plural", knownGap: "finding: \"invoices\" does not match \"invoice\", and nothing found ends in an error", gapProblem: "ask unavailable", gapProblemByMode: map[scenarioMode]string{modeFakeGen: "cited 0 of required 1"}, question: "anything about invoices?", mustCite: []string{"mail-inbox"}},
		{name: "vpn-expire", question: "when does my vpn certificate expire", mustCite: []string{"mail-inbox"}},
		{name: "pdfs-opened", knownGap: "finding: \"pdfs\" does not match \".pdf\" window titles", gapProblem: "insufficient=true", question: "which pdfs did I open", mustCite: []string{"preview-programme", "preview-school", "preview-resume"}, minCite: 2},
		{name: "youssef-background", knownGap: "finding: \"youssef's background\" is treated as a person without that detail", gapProblem: "insufficient=true", question: "what's youssef's background", mustCite: []string{"preview-resume"}},
		{name: "pentest-goals", knownGap: "finding: a question about a document is not recognised as a question about memory", gapProblem: "ask unavailable", gapProblemByMode: map[scenarioMode]string{modeFakeGen: "cited 0 of required 1"}, question: "what are the goals in the pentest plan", mustCite: []string{"notion-pentest-plan"}},
	}
}

// readingScenarios check the answer a person reads when no model is set up:
// the lines that decide the question, without the window's menus and sidebars.
func readingScenarios() []recallScenario {
	return []recallScenario{
		{name: "grandma-dinner", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"Search or start a new chat\"", gapModes: []scenarioMode{modeNoModel}, question: "when is grandma's birthday dinner", mustCite: []string{"wa-mama-dinner"},
			answerHas: []string{"Saturday 21 November at 18:30", "WhatsApp · Mama", "11 Nov"}, answerLacks: []string{"Search or start a new chat", "Archived", "Voetbal ouders U9"}},
		{name: "mama-bring", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"Search or start a new chat\"", gapModes: []scenarioMode{modeNoModel}, question: "what did mama ask me to bring", mustCite: []string{"wa-mama-dinner"},
			answerHas: []string{"Can you bring the dessert?"}, answerLacks: []string{"Search or start a new chat"}},
		{name: "plumber-when", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"Starred\"", gapModes: []scenarioMode{modeNoModel}, question: "when does the plumber come", mustCite: []string{"wa-lotte-plumber"},
			answerHas: []string{"Tuesday between 8 and 10"}, answerLacks: []string{"Starred", "Jeroen Maes"}},
		{name: "energy-bill", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"File Edit View\"", gapModes: []scenarioMode{modeNoModel}, question: "how much is my energy bill", mustCite: []string{"mail-energy"},
			answerHas: []string{"Amount due: 142,37 euro"}, answerLacks: []string{"File Edit View"}},
		{name: "energy-bill-due", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"File Edit View\"", gapModes: []scenarioMode{modeNoModel}, question: "when do I have to pay the energy bill", mustCite: []string{"mail-energy"},
			answerHas: []string{"Please pay before 28 November 2026"}, answerLacks: []string{"File Edit View", "Reply  Reply All"}},
		{name: "tiramisu-mascarpone", question: "how much mascarpone do I need for the tiramisu", mustCite: []string{"safari-recipe"},
			answerHas: []string{"500 g mascarpone"}},
		{name: "hotel-confirmation", question: "what's my hotel confirmation number", mustCite: []string{"safari-hotel"},
			answerHas: []string{"Confirmation number: HX-48213"}},
		{name: "hotel-checkin", question: "when do we check in at the hotel", mustCite: []string{"safari-hotel"},
			answerHas: []string{"Check-in: Friday 4 December 2026 from 15:00"}},
		{name: "shopping-list", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"File Edit Format View\"", gapModes: []scenarioMode{modeNoModel}, question: "what's on my shopping list", mustCite: []string{"notes-shopping"},
			answerHas: []string{"milk", "dishwasher tablets"}, answerLacks: []string{"File Edit Format View"}},
		{name: "parent-teacher", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"File Edit View Go Tools\"", gapModes: []scenarioMode{modeNoModel}, question: "when is the parent teacher meeting", mustCite: []string{"preview-school"},
			answerHas: []string{"Thursday 26 November at 19:00"}, answerLacks: []string{"File Edit View Go Tools"}},
		{name: "dima-retest-readable", knownGap: "reading: the passage starts at the top of the window", gapProblem: "answer shows \"Direct messages\"", gapModes: []scenarioMode{modeNoModel}, question: "what did Dima say about the pentest retest?", mustCite: []string{"slack-dima-retest"},
			answerHas: []string{"the Orfit external retest is scheduled for Thursday 20 November", "Slack · Dima Vermeulen"}, answerLacks: []string{"Direct messages", "# general", "File Edit View"}},
		{name: "venice-key-readable", knownGap: "reading: the passage is a fixed-size window, not the matching lines", gapProblem: "answer shows \"fix flaky test 12\"", gapModes: []scenarioMode{modeNoModel}, question: "where is the API key for venice stored again?", mustCite: []string{"terminal-venice"},
			answerHas: []string{"op://Infra/venice/api-key"}, answerLacks: []string{"fix flaky test 12"}},
		{name: "thermal-limits", question: "what did the article say about thermal limits", mustCite: []string{"orion-article"},
			answerHas: []string{"depends on thermal limits"}},
		{name: "article-conclusion", question: "what was the conclusion of the article about local LLMs", mustCite: []string{"orion-article"},
			answerHas: []string{"Local LLMs are now practical for private work"}},
		{name: "nothing-found", knownGap: "reading: the nothing-found message is written for engineers", gapProblem: "answer shows \"bounded memory search\"", gapModes: []scenarioMode{modeNoModel}, question: "what did I discuss with Marco?", insufficient: true, mustNotCite: []string{"any"},
			answerLacks: []string{"bounded memory search"}},
	}
}

// timeScenarios check how a question's time words scope and order the answer.
func timeScenarios() []recallScenario {
	return []recallScenario{
		{name: "friday", question: "what did I do on friday", mustCite: []string{"slack-samira-1", "safari-doctor", "wa-lotte-nl", "safari-hotel"}, minCite: 2, mustNotCite: []string{"orion-article", "slack-dima-*"}},
		{name: "weekend", knownGap: "time: \"my weekend\" is not a time range", gapProblem: "cited forbidden orion-article", question: "summarize my weekend", mustCite: []string{"slack-dima-1", "slack-dima-2", "slack-dima-retest", "teams-idelux", "preview-programme", "safari-recipe", "notes-shopping", "safari-parcel"}, minCite: 2,
			mustNotCite: []string{"orion-article", "notion-pentest-plan", "voice-youssef", "slack-samira-1", "safari-doctor"}},
		{name: "around-two-yesterday", knownGap: "time: \"around 2pm\" does not narrow the day", gapProblem: "cited forbidden finder-downloads", gapModes: []scenarioMode{modeNoModel}, question: "what was I doing around 2pm yesterday", mustCite: []string{"teams-idelux", "slack-dima-retest"}, minCite: 1,
			mustNotCite: []string{"finder-downloads", "slack-samira-3", "orion-article"}},
		{name: "samira-latest", knownGap: "time: \"the last thing\" does not mean the newest", gapProblem: "insufficient=true", question: "what was the last thing samira asked me", lead: "slack-samira-4"},
		{name: "apps-today", knownGap: "time: \"which apps\" is not answered from tracked activity", gapProblem: "answer lacks \"Orion\"", gapModes: []scenarioMode{modeNoModel}, question: "which apps did I use today", answerHas: []string{"Orion", "Notion"}, answerLacks: []string{"Saved passages"}},
	}
}
