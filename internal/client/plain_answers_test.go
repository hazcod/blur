package client

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/testdir"
)

// aiOffClient is a client set up the way the app is when AI is switched off.
func aiOffClient(t *testing.T) *Client {
	t.Helper()
	c, store, at := todayTaskClient(t)
	c.localAI = &localAIController{path: filepath.Join(testdir.Private(t), "ai.json"), service: notes.NewService(store, nil, func() time.Time { return at })}
	return c
}

func TestAskShowsATaskAsASentence(t *testing.T) {
	c := aiOffClient(t)
	if _, err := c.CreateTask(context.Background(), "Book the boiler visit with Piet", nil); err != nil {
		t.Fatal(err)
	}
	result, err := c.AskMemory(context.Background(), "What do you remember about the boiler?")
	if err != nil || len(result.Sources) != 1 {
		t.Fatal(result, err)
	}
	text := result.Answer.Text
	if !strings.Contains(text, "[1] Your task, saved ") || !strings.Contains(text, "\n“Book the boiler visit with Piet”\nOpen.") || strings.Contains(text, "Current state") || strings.Contains(text, "Z\n") || strings.Contains(text, "Updated:") {
		t.Fatalf("answer = %q", text)
	}
	label, row, caption := askSourceCopy(result.Sources[0], time.Now())
	if label != "Task" || row != "“Book the boiler visit with Piet”\nOpen." || !strings.HasPrefix(caption, "Saved ") || strings.Contains(caption, "T1") {
		t.Fatalf("source row = %q %q %q", label, row, caption)
	}
}

func TestNothingFoundWithAIOffSaysSo(t *testing.T) {
	c := aiOffClient(t)
	if _, err := c.CreateTask(context.Background(), "Book the boiler visit with Piet", nil); err != nil {
		t.Fatal(err)
	}
	result, err := c.AskMemory(context.Background(), "Anything about zeppelins?")
	want := "I found nothing about that in what you saved. AI is off, so I matched exact words only; try a word you remember seeing, the app, or the day. For questions that go beyond your own memory, turn on a model in Settings → AI."
	if err != nil || result.Answer.Text != want {
		t.Fatalf("answer = %q %v", result.Answer.Text, err)
	}
}

func TestGreyLinesSayEachFactOnce(t *testing.T) {
	off, on := LocalAISettings{}, LocalAISettings{Enabled: true, Provider: ProviderApple}
	empty := assistant.Result{Direct: true, CoverageLimited: true, Answer: assistant.Answer{InsufficientEvidence: true}}
	quoted := assistant.Result{Direct: true, Sources: []assistant.Evidence{{SourceID: "a"}}}
	for _, test := range []struct {
		name     string
		result   assistant.Result
		settings LocalAISettings
		want     string
	}{
		{"nothing found", empty, off, ""},
		{"nothing found with a model", empty, on, ""},
		{"passages with AI off", quoted, off, ""},
		{"passages shown directly with a model on", quoted, on, "Saved evidence shown directly"},
	} {
		if made, coverage := askAnswerNotes(test.result, test.settings); made+coverage != test.want {
			t.Errorf("%s: %q %q, want %q", test.name, made, coverage, test.want)
		}
	}
	turns := appendQuickConversation(nil, "q", empty)
	if got := quickTurnMeta(turns[0]); got != "" {
		t.Errorf("quick panel says %q under an answer with no sources", got)
	}
}

func TestPreviewsAreCutBetweenWords(t *testing.T) {
	long := strings.Repeat("word ", answerPreviewRunes)
	preview, truncated := answerPreview("x " + long)
	if !truncated || !strings.HasSuffix(preview, "word…") {
		t.Fatalf("answer preview ends %q", preview[len(preview)-12:])
	}
	if got := compactPreviewText("a morning suits me best", 22); got != "a morning suits me…" {
		t.Fatalf("compact preview = %q", got)
	}
	turns := appendQuickConversation(nil, "q", assistant.Result{Answer: assistant.Answer{Text: "x " + strings.Repeat("word ", quickConversationBytes)}})
	if !strings.HasSuffix(turns[0].answer, "word…") {
		t.Fatalf("quick answer ends %q", turns[0].answer[len(turns[0].answer)-12:])
	}
}

func TestCutAtWordStaysInsideTheText(t *testing.T) {
	for _, test := range []struct {
		name, text string
		cut        int
		want       string
	}{
		{"cut past the end keeps everything", "short text", 40, "short text"},
		{"cut at the end keeps everything", "short text ", 11, "short text"},
		{"negative cut keeps nothing", "short text", -3, ""},
		{"cut inside a letter backs up to its start", "één twee", 1, ""},
		{"cut in a word backs up to the space", "a morning suits me best", 21, "a morning suits me"},
		{"one long run is cut where it is", "https://example.com/a/very/long/address", 20, "https://example.com/"},
	} {
		if got := cutAtWord(test.text, test.cut); got != test.want {
			t.Errorf("%s: cutAtWord(%q, %d) = %q, want %q", test.name, test.text, test.cut, got, test.want)
		}
	}
}
