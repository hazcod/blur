package client

import (
	"strings"
	"testing"

	"github.com/golang-gui/goui/ui"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/notes"
)

// With no model a question is a search of saved memory. Both Ask surfaces say
// so while it runs, and neither names a model or says it is asking one.
func TestPendingAskWithoutAModelSaysItIsSearching(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	app := &quickDashboardApp{}
	const question = "what did mama say about dinner"
	page := &desktop{app: app, client: c, page: "Ask", askLoading: true, askQuestion: question}
	text := mountedLibraryText(t, page.askView())
	if !strings.Contains(text, "Searching your saved memory…") || strings.Contains(text, "Ollama") || strings.Contains(text, "Asking") {
		t.Fatalf("Ask page while a question runs with no model:\n%s", text)
	}
	quick := &desktop{app: app, client: c, quickPanelMounted: true, quickAskPending: true, askLoading: true, askQuestion: question}
	if got, want := mountedLibraryText(t, ui.VBox(quick.quickTranscriptRows()...)), "Searching memories… Esc to stop"; got != want {
		t.Fatalf("quick panel while a question runs with no model = %q, want %q", got, want)
	}
}

func TestAskDoesNotRepeatUnverifiedAnswerNoticeBelowTheAnswer(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	d := &desktop{
		app:    &quickDashboardApp{},
		client: c,
		page:   "Ask",
		askResult: &assistant.Result{
			Answer:          assistant.Answer{Text: "The model answer could not be verified.\n\nSaved passages:\n\n[1] “The launch date is Monday.”"},
			Sources:         []assistant.Evidence{{SourceID: strings.Repeat("a", 64), AppID: "com.apple.mail", Text: "The launch date is Monday."}},
			GenerationIssue: assistant.GenerationInvalidResponse,
			SentItems:       1,
		},
	}
	text := mountedLibraryText(t, d.askView())
	if count := strings.Count(text, "The model answer could not be verified"); count != 1 {
		t.Fatalf("unverified-answer warning appeared %d times:\n%s", count, text)
	}
	if !strings.Contains(text, "The launch date is Monday.") {
		t.Fatalf("saved source disappeared with the duplicate notice:\n%s", text)
	}
}

func TestAskLabelsEvidenceForAnUnansweredAttributeAsRelated(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	d := &desktop{
		app:    &quickDashboardApp{},
		client: c,
		page:   "Ask",
		askResult: &assistant.Result{
			Answer:  assistant.Answer{Text: "I found related information about Mira, but not the deployment deadline.", InsufficientEvidence: true},
			Sources: []assistant.Evidence{{SourceID: strings.Repeat("b", 64), AppID: "sh.blur.notes", AppName: "Notes", Text: "The rollback owner is Mira."}},
			Plan:    assistant.Plan{Kind: assistant.KindEntity, Entity: "Mira", Question: "What is Mira's deployment deadline?"},
			Direct:  true,
		},
	}
	text := mountedLibraryText(t, d.askView())
	if !strings.Contains(text, "not the deployment deadline") || !strings.Contains(text, "Related sources") || strings.Contains(text, "\nSources\n") {
		t.Fatalf("unanswered attribute did not explain or label its supporting context:\n%s", text)
	}
}

func TestAskUnavailableCopyDoesNotRequireOllamaForApple(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		for _, repair := range []bool{true, false} {
			got := askUnavailableCopy(LocalAISettings{Provider: ProviderApple, Enabled: enabled}, repair)
			if strings.Contains(got, "Ollama") || !strings.Contains(got, "AI settings") {
				t.Errorf("Apple enabled=%t repair=%t: %s", enabled, repair, got)
			}
		}
	}
}

func TestQuickPanelPendingLabel(t *testing.T) {
	if got := quickPanelPendingLabel("What is 2+2?", true); got != "Asking… Esc to stop" {
		t.Fatalf("general label = %q", got)
	}
	if got := quickPanelPendingLabel("What was the launch decision?", true); got != "Searching memories… Esc to stop" {
		t.Fatalf("memory label = %q", got)
	}
	for _, question := range []string{"What is 2+2?", "What was the launch decision?"} {
		if got := quickPanelPendingLabel(question, false); got != "Searching memories… Esc to stop" {
			t.Fatalf("label without a model = %q", got)
		}
	}
}

func TestAskProgressLabel(t *testing.T) {
	remote := LocalAISettings{Provider: ProviderOpenAICompatible, RemoteAskEnabled: true}
	cases := []struct {
		settings LocalAISettings
		question string
		model    bool
		want     string
	}{
		{LocalAISettings{}, "What was the launch decision?", false, "Searching your saved memory…"},
		{LocalAISettings{}, "What is 2+2?", false, "Searching your saved memory…"},
		{LocalAISettings{}, "What was the launch decision?", true, "Searching local memory and asking Ollama…"},
		{LocalAISettings{}, "What is 2+2?", true, "Asking Ollama…"},
		{remote, "What was the launch decision?", true, "Searching local memory and asking the configured provider…"},
		{remote, "What is 2+2?", true, "Asking the configured provider…"},
	}
	for _, c := range cases {
		if got := askProgressLabel(c.settings, c.question, c.model); got != c.want {
			t.Errorf("askProgressLabel(%q) = %q, want %q", c.question, got, c.want)
		}
	}
}

func TestAskPageDoesNotClaimAModelWhenNoneIsAsked(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	d := &desktop{app: &quickDashboardApp{}, client: c, page: "Ask", askLoading: true, askQuestion: "what did mama say"}
	text := mountedLibraryText(t, d.askView())
	if !strings.Contains(text, "Searching your saved memory…") || strings.Contains(text, "Ollama") {
		t.Fatalf("progress names a model that is not asked:\n%s", text)
	}
}

func TestAskUsesModelMatchesTheAskService(t *testing.T) {
	var absent *Client
	bare := NewClient(&testData{})
	defer bare.Close()
	if absent.AskUsesModel() || bare.AskUsesModel() {
		t.Fatal("client without AI claims a model")
	}
	controller := &localAIController{service: notes.NewService(nil, &noteProcessingExtractor{}, nil), settings: LocalAISettings{Provider: ProviderApple, Model: AppleSystemModel}, askModel: &appleAskStub{}}
	c := NewClient(&testData{}).WithLocalAI(controller)
	defer c.Close()
	for _, enabled := range []bool{false, true} {
		controller.mu.Lock()
		controller.settings.Enabled = enabled
		controller.mu.Unlock()
		if _, ok := controller.askService(c); ok != enabled || c.AskUsesModel() != enabled {
			t.Fatalf("enabled=%t: service=%t uses model=%t", enabled, ok, c.AskUsesModel())
		}
	}
}
