package client

import (
	"context"
	"errors"
	"slices"
	"sort"
	"time"

	"github.com/hazcod/blur/internal/notes"
	"github.com/hazcod/blur/internal/today"
)

// A full Today projection can leave explicit suggestions in their immutable
// note source. Once a review frees space, rescan source IDs in the background.
// This is a bounded recovery pass, not a durable cursor for arbitrary backlogs.
func (c *Client) suggestionProjectionFull(ctx context.Context, date string) bool {
	return c.suggestionProjectionAtLeast(ctx, date, today.MaxTodos)
}

func (c *Client) suggestionProjectionAtLeast(ctx context.Context, date string, minimum int) bool {
	if c == nil || c.data == nil || c.notes == nil {
		return false
	}
	snapshot, found, err := c.data.GetTodaySnapshot(ctx, date)
	return err == nil && found && len(snapshot.TodoCandidates) >= minimum
}

func (c *Client) suggestionRecoveryFailed(date string) bool {
	c.suggestionRecoveryMu.Lock()
	defer c.suggestionRecoveryMu.Unlock()
	return c.suggestionRecoveryErrors[date]
}

func (c *Client) invalidateSuggestionRecovery() {
	c.suggestionRecoveryMu.Lock()
	clear(c.suggestionRecoveryPending)
	clear(c.suggestionRecoveryAfter)
	clear(c.suggestionRecoveryErrors)
	c.suggestionRecoveryMu.Unlock()
	c.noteProcessingChanged()
}

func (c *Client) queueSuggestionRecovery(date string, epoch uint64) {
	if c == nil || !validDate(date) {
		return
	}
	if _, ok := c.notes.(*notes.Service); !ok {
		return
	}
	c.suggestionRecoveryMu.Lock()
	if c.suggestionRecoveryPending == nil {
		c.suggestionRecoveryPending = make(map[string]uint64)
	}
	c.suggestionRecoveryPending[date] = epoch
	if c.suggestionRecoveryRunning {
		c.suggestionRecoveryMu.Unlock()
		c.noteProcessingChanged()
		return
	}
	ctx, done, err := c.beginOperation(context.Background(), noteOperationTimeout)
	if err != nil {
		delete(c.suggestionRecoveryPending, date)
		c.suggestionRecoveryMu.Unlock()
		return
	}
	c.suggestionRecoveryRunning = true
	c.suggestionRecoveryMu.Unlock()
	c.noteProcessingChanged()
	go c.runSuggestionRecovery(ctx, done)
}

func (c *Client) runSuggestionRecovery(ctx context.Context, done func()) {
	defer done()
	for {
		c.suggestionRecoveryMu.Lock()
		c.suggestionRecoveryActive = false
		var date string
		var epoch uint64
		for key, value := range c.suggestionRecoveryPending {
			date, epoch = key, value
			delete(c.suggestionRecoveryPending, key)
			break
		}
		if date == "" || ctx.Err() != nil {
			if ctx.Err() != nil {
				if c.suggestionRecoveryErrors == nil {
					c.suggestionRecoveryErrors = make(map[string]bool)
				}
				if date != "" {
					c.suggestionRecoveryErrors[date] = true
				}
				for pending := range c.suggestionRecoveryPending {
					c.suggestionRecoveryErrors[pending] = true
				}
				clear(c.suggestionRecoveryPending)
			}
			c.suggestionRecoveryRunning = false
			c.suggestionRecoveryMu.Unlock()
			c.noteProcessingChanged()
			return
		}
		c.suggestionRecoveryActive = true
		c.suggestionRecoveryMu.Unlock()
		c.noteProcessingChanged()
		request, cancel := context.WithCancel(ctx)
		id, stable := c.registerAskEpoch(cancel, &epoch)
		if !stable {
			cancel()
			continue
		}
		err := c.recoverExplicitSuggestions(request, date, epoch)
		c.unregisterAsk(id)
		cancel()
		c.suggestionRecoveryMu.Lock()
		if err == nil {
			delete(c.suggestionRecoveryErrors, date)
		} else if !errors.Is(err, ErrMemoryChanging) && !errors.Is(err, context.Canceled) {
			if c.suggestionRecoveryErrors == nil {
				c.suggestionRecoveryErrors = make(map[string]bool)
			}
			c.suggestionRecoveryErrors[date] = true
		}
		c.suggestionRecoveryMu.Unlock()
	}
}

func (c *Client) recoverExplicitSuggestions(ctx context.Context, date string, epoch uint64) error {
	service, ok := c.notes.(*notes.Service)
	if !ok {
		return nil
	}
	snapshot, found, err := c.data.GetTodaySnapshot(ctx, date)
	if err != nil || !found || len(snapshot.TodoCandidates) >= today.MaxTodos {
		return err
	}
	// Legacy "Local" snapshots do not preserve the zone that defined the
	// original day. The current machine zone cannot safely reconstruct it.
	if snapshot.Zone == "Local" {
		return notes.ErrWindowedSuggestionsUnavailable
	}
	zone, err := loadZone(snapshot.Zone)
	if err != nil {
		return err
	}
	start, err := time.ParseInLocation("2006-01-02", date, zone)
	if err != nil {
		return err
	}
	end := start.AddDate(0, 0, 1)
	count := len(snapshot.TodoCandidates)
	known := make(map[string]bool, count)
	for _, item := range snapshot.TodoCandidates {
		known[item.ID] = true
	}
	c.suggestionRecoveryMu.Lock()
	after := c.suggestionRecoveryAfter[date]
	c.suggestionRecoveryMu.Unlock()
	startSource := sort.Search(len(snapshot.SourceIDs), func(i int) bool { return snapshot.SourceIDs[i] > after })
	var firstError error
	for i := 0; i < len(snapshot.SourceIDs); i++ {
		sourceID := snapshot.SourceIDs[(startSource+i)%len(snapshot.SourceIDs)]
		if err := ctx.Err(); err != nil {
			return err
		}
		if !c.MemoryReadCurrent(epoch) {
			return ErrMemoryChanging
		}
		if !validRecapSourceID(sourceID) {
			continue
		}
		result, err := service.ProcessSavedNoteReceiptInWindow(ctx, sourceID, start, end, func(write func() error) error {
			return c.CommitDerivedMemory(epoch, write)
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		if !c.MemoryReadCurrent(epoch) {
			return ErrMemoryChanging
		}
		if errors.Is(err, notes.ErrSourceUnavailable) {
			continue
		}
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrMemoryChanging) {
				return err
			}
			if firstError == nil {
				firstError = err
			}
			continue
		}
		if result.Processing == notes.ProcessingInvalidOutput {
			if firstError == nil {
				firstError = notes.ErrInvalid
			}
			continue
		}
		if len(result.Proposals) == 0 && !result.ProposalsPaged {
			continue
		}
		current, found, err := c.data.GetTodaySnapshot(ctx, date)
		if err != nil {
			return err
		}
		if !found {
			return ErrMemoryChanging
		}
		recovered := false
		nextKnown := make(map[string]bool, len(current.TodoCandidates))
		for _, item := range current.TodoCandidates {
			nextKnown[item.ID] = true
			if !known[item.ID] && slices.Contains(item.SourceIDs, sourceID) {
				recovered = true
			}
		}
		known = nextKnown
		if recovered {
			if err := c.CommitDerivedMemory(epoch, func() error {
				c.suggestionRecoveryMu.Lock()
				defer c.suggestionRecoveryMu.Unlock()
				if c.suggestionRecoveryAfter == nil {
					c.suggestionRecoveryAfter = make(map[string]string)
				}
				c.suggestionRecoveryAfter[date] = sourceID
				return nil
			}); err != nil {
				return err
			}
		}
		if len(current.TodoCandidates) != count || recovered {
			count = len(current.TodoCandidates)
			c.notifyTasksChanged()
		}
		if count >= today.MaxTodos {
			break
		}
	}
	return firstError
}
