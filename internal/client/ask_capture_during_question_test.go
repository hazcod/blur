package client

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
)

// askWriteProbe runs a write in the middle of one question's reads, the way
// capture and deletion interleave with a person waiting for an answer.
type askWriteProbe struct {
	*durable.Store
	mu     sync.Mutex
	reads  int
	during func()
}

func (p *askWriteProbe) afterRead() {
	p.mu.Lock()
	p.reads++
	during := p.during
	p.mu.Unlock()
	if during != nil {
		during()
	}
}

func (p *askWriteProbe) arm(during func()) {
	p.mu.Lock()
	p.reads, p.during = 0, during
	p.mu.Unlock()
}

func (p *askWriteProbe) disarm() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.during = nil
	return p.reads
}

func (p *askWriteProbe) ListActivitySegmentsForDates(ctx context.Context, dates []string, limit int) ([]activity.Segment, error) {
	rows, err := p.Store.ListActivitySegmentsForDates(ctx, dates, limit)
	p.afterRead()
	return rows, err
}

func (p *askWriteProbe) GetSourceEvidence(ctx context.Context, id string) (capture.Evidence, bool, error) {
	evidence, found, err := p.Store.GetSourceEvidence(ctx, id)
	p.afterRead()
	return evidence, found, err
}

func askWriteProbeCorpus(t *testing.T) (*scenarioCorpus, *askWriteProbe) {
	t.Helper()
	var probe *askWriteProbe
	corpus := newScenarioCorpusOver(t, func(store *durable.Store) Data {
		probe = &askWriteProbe{Store: store}
		return probe
	})
	return corpus, probe
}

// Capture is continuous. Answers that total tracked time, read a whole page or
// draw on a recording were bound to every committed write, so a screen capture
// that arrived while one was prepared rejected it as "memory is changing".
func TestAskSurvivesAScreenCaptureThatArrivesWhileItIsAnswered(t *testing.T) {
	corpus, probe := askWriteProbeCorpus(t)
	ctx := context.Background()
	captures := 0
	for _, question := range []string{
		"what did I do today",
		"how long did I spend in slack yesterday",
		"summarize that article I read in Orion about local LLMs",
	} {
		t.Run(question, func(t *testing.T) {
			// The first question after open also warms caches; measure the second.
			if _, err := corpus.client.AskMemory(ctx, question); err != nil {
				t.Fatalf("quiet memory: %v", err)
			}
			probe.arm(nil)
			quiet, err := corpus.client.AskMemory(ctx, question)
			quietReads := probe.disarm()
			if err != nil {
				t.Fatalf("quiet memory: %v", err)
			}
			if quiet.Publication == nil {
				t.Fatal("fixture answer is not bound to a store read, so it proves nothing about captures")
			}
			before := captures
			probe.arm(func() {
				captures++
				observation, err := capture.SanitizeObservation("com.apple.TextEdit", "", fmt.Sprintf("Draft letter about the garden fence, paragraph %d.", captures), 1024)
				if err != nil {
					t.Errorf("capture during the question: %v", err)
					return
				}
				if err := probe.Store.PutObservationAt(context.Background(), observation, time.Now().UTC()); err != nil {
					t.Errorf("capture during the question: %v", err)
				}
			})
			busy, err := corpus.client.AskMemory(ctx, question)
			busyReads := probe.disarm()
			if err != nil {
				t.Fatalf("a screen capture during the question rejected it: %v", err)
			}
			if captures == before {
				t.Fatal("no capture arrived during the question; the probe is not on this path")
			}
			// A capture must not even cause a silent second read of memory.
			if busyReads != quietReads {
				t.Fatalf("a capture restarted the question: %d reads, %d in quiet memory", busyReads, quietReads)
			}
			if busy.Answer.Text != quiet.Answer.Text {
				t.Fatalf("a capture changed the answer:\nquiet: %s\nbusy:  %s", quiet.Answer.Text, busy.Answer.Text)
			}
		})
	}
}

// Narrowing those reads to "everything except new captures" must not weaken
// them: a change to what an answer says still rejects it, and the bounded
// re-read gives up instead of answering from memory that keeps moving.
func TestAskGivesUpWhileWhatItReadsKeepsChanging(t *testing.T) {
	corpus, probe := askWriteProbeCorpus(t)
	ctx := context.Background()
	changes := 0
	for _, question := range []string{
		"what did I do today",
		"how long did I spend in slack yesterday",
	} {
		t.Run(question, func(t *testing.T) {
			before := changes
			probe.arm(func() {
				changes++
				at := corpus.now.Add(-time.Duration(changes) * time.Minute)
				segment := activity.Segment{ID: fmt.Sprintf("during-question-%d", changes), AppID: "com.apple.TextEdit", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second)}
				if err := probe.Store.PutActivitySegment(context.Background(), segment); err != nil {
					t.Errorf("activity during the question: %v", err)
				}
			})
			result, err := corpus.client.AskMemory(ctx, question)
			probe.disarm()
			if !errors.Is(err, ErrMemoryChanging) {
				t.Fatalf("an answer was published across a change to tracked activity: err=%v answer=%q", err, result.Answer.Text)
			}
			if changes-before < askMemoryAttempts {
				t.Fatalf("memory was read %d times, want at least %d bounded attempts", changes-before, askMemoryAttempts)
			}
		})
	}
}

// The answer read is the fence behind those answers: new captures pass,
// erasure and committed activity do not.
func TestAnswerReadPassesNewCapturesButNotErasure(t *testing.T) {
	corpus, probe := askWriteProbeCorpus(t)
	c, ctx := corpus.client, context.Background()
	begin := func() memoryReadPublication {
		t.Helper()
		read, stable := c.beginAnswerPublication()
		if !stable {
			t.Fatal("answer read unavailable in quiet memory")
		}
		return read
	}
	read := begin()
	observation, err := capture.SanitizeObservation("com.apple.TextEdit", "", "A page seen while the answer was prepared.", 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Store.PutObservationAt(ctx, observation, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if !read.publish(c, func() {}) {
		t.Fatal("a new capture rejected the answer read")
	}
	var erasable []string
	for label, id := range corpus.ids {
		if strings.HasPrefix(label, "slack-") && id != "" {
			erasable = append(erasable, id)
		}
	}
	slices.Sort(erasable)
	if len(erasable) == 0 {
		t.Fatal("fixture has no erasable capture")
	}
	if err := probe.Store.DeleteObservationRecord(ctx, erasable[0]); err != nil {
		t.Fatal(err)
	}
	if read.publish(c, func() {}) {
		t.Fatal("erasure did not reject the answer read")
	}
	read = begin()
	at := corpus.now.Add(-time.Hour)
	if err := probe.Store.PutActivitySegment(ctx, activity.Segment{ID: "after-answer-read", AppID: "com.apple.TextEdit", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if read.publish(c, func() {}) {
		t.Fatal("committed activity did not reject the answer read")
	}
}

// One change that crosses a question invalidates that read only: the question
// is read again from settled memory instead of being handed back to the person.
func TestAskReadsAgainAfterMemoryChangesOnce(t *testing.T) {
	corpus, probe := askWriteProbeCorpus(t)
	ctx := context.Background()
	const question = "how long did I spend in slack yesterday"
	quiet, err := corpus.client.AskMemory(ctx, question)
	if err != nil {
		t.Fatalf("quiet memory: %v", err)
	}
	changed := false
	probe.arm(func() {
		if changed {
			return
		}
		changed = true
		// Unrelated to Slack and to yesterday: the settled answer is the same.
		at := corpus.now.Add(-time.Minute)
		if err := probe.Store.PutActivitySegment(context.Background(), activity.Segment{ID: "once-during-question", AppID: "com.apple.TextEdit", WallStart: at, WallEnd: at.Add(time.Second), Duration: int64(time.Second)}); err != nil {
			t.Errorf("activity during the question: %v", err)
		}
	})
	result, err := corpus.client.AskMemory(ctx, question)
	probe.disarm()
	if err != nil {
		t.Fatalf("one change during the question handed it back: %v", err)
	}
	if !changed {
		t.Fatal("no change arrived during the question; the probe is not on this path")
	}
	if result.Answer.Text != quiet.Answer.Text {
		t.Fatalf("the re-read answer differs:\nquiet: %s\nafter: %s", quiet.Answer.Text, result.Answer.Text)
	}
}

// A question asked while a write is in flight waits for it, briefly, instead
// of starting on memory it could never publish from.
func TestAskWaitsForAWriteInFlightBeforeItBegins(t *testing.T) {
	corpus := newScenarioCorpus(t)
	ctx := context.Background()
	const question = "how long did I spend in slack yesterday"
	quiet, err := corpus.client.AskMemory(ctx, question)
	if err != nil {
		t.Fatalf("quiet memory: %v", err)
	}
	entered, release, written := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		written <- corpus.store.Update(ctx, func(*durable.Tx) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	if _, stable := corpus.client.beginAnswerPublication(); stable {
		t.Fatal("fixture write is not in flight")
	}
	// Always let the write finish, also when the question fails first: a
	// write left in flight would block the store from closing.
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	defer finish()
	timer := time.AfterFunc(20*time.Millisecond, finish)
	defer timer.Stop()
	result, err := corpus.client.AskMemory(ctx, question)
	finish()
	if writeErr := <-written; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil {
		t.Fatalf("a write in flight when the question began rejected it: %v", err)
	}
	if result.Answer.Text != quiet.Answer.Text {
		t.Fatalf("the answer differs:\nquiet: %s\nafter: %s", quiet.Answer.Text, result.Answer.Text)
	}
}
