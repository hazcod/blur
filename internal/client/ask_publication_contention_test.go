package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage/durable"
)

type busyAskTopicStore struct {
	*durable.Store
	busy   int
	onBusy func()
}

func (s *busyAskTopicStore) PublishTopicRead(epoch uint64, publish func()) bool {
	if s.busy > 0 {
		s.busy--
		if s.onBusy != nil {
			f := s.onBusy
			s.onBusy = nil
			f()
		}
		return false
	}
	return s.Store.PublishTopicRead(epoch, publish)
}

func TestAskPublicationContentionAndDeletion(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(map[bool]string{false: "busy_then_ready", true: "deleted_during_contention"}[deleted], func(t *testing.T) {
			c := libraryNameFixture(t, "Mira")
			store := c.data.(*durable.Store)
			data := &busyAskTopicStore{Store: store, busy: 1}
			if deleted {
				source, err := capture.SanitizeObservation("editor.app", "work.example", "Mira owns the vendor contract renewal.", 4096)
				if err != nil {
					t.Fatal(err)
				}
				data.onBusy = func() {
					if err := store.DeleteObservationRecord(context.Background(), source.ContentID()); err != nil {
						t.Fatal(err)
					}
				}
			}
			c.data = data
			if deleted {
				// One read: this case pins that the read crossed by the deletion is rejected.
				c.askAttemptLimit = 1
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			got, err := c.AskMemory(ctx, "What do you remember about Mira?")
			if deleted {
				if !errors.Is(err, ErrMemoryChanging) || len(got.Sources) != 0 || got.Answer.Text != "" {
					t.Fatalf("deleted evidence escaped: %+v, %v", got, err)
				}
			} else if err != nil || len(got.Sources) == 0 {
				t.Fatalf("brief contention interrupted Ask: %+v, %v", got, err)
			}
		})
	}
}

func TestAskRetryIsContextBoundedAndUIDoesNotWait(t *testing.T) {
	c := libraryNameFixture(t, "Mira")
	store := c.data.(*durable.Store)
	data := &busyAskTopicStore{Store: store, busy: 100000}
	c.data = data
	read, stable := c.beginTopicPublication()
	if !stable {
		t.Fatal("fixture could not begin read")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if read.validateAskRead(ctx, c) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("busy validation did not stop on context deadline")
	}
	before := data.busy
	published := (&memoryAnswerPublication{client: c, read: read}).Publish(func() { t.Error("busy read published") })
	if published || data.busy != before-1 {
		t.Fatal("UI publication retried or published a busy read")
	}
}
