package client

import (
	"context"

	"github.com/hazcod/blur/internal/assistant"
)

// beginAIAsk keeps selection and cancellation registration in one policy read
// window. A configuration writer cannot retire a model between those steps.
// The lock is released before retrieval or inference starts.
func (c *Client) beginAIAsk(ctx context.Context) (*assistant.Service, context.Context, func(), error) {
	c.aiPolicyMu.RLock()
	defer c.aiPolicyMu.RUnlock()
	service, ok := c.localAI.askService(c)
	if !ok {
		service = assistant.NewService(c, nil, nil, assistant.ContextTokenLimit)
	}
	askCtx, cancel := context.WithCancel(ctx)
	requestID, registered := c.registerAsk(cancel)
	if !registered {
		cancel()
		return nil, nil, nil, ErrMemoryChanging
	}
	return service, askCtx, func() {
		cancel()
		c.unregisterAsk(requestID)
	}, nil
}

// answerModelOff reports that the person switched AI off, as opposed to a
// selected model that is not working.
func (c *Client) answerModelOff() bool {
	c.aiPolicyMu.RLock()
	defer c.aiPolicyMu.RUnlock()
	if c.localAI == nil {
		return false
	}
	c.localAI.mu.RLock()
	defer c.localAI.mu.RUnlock()
	return !c.localAI.settings.Enabled && !c.localAI.needsRepair
}

func (c *Client) configureAIPolicy(ctx context.Context, settings LocalAISettings, credential ...string) error {
	opCtx, done, err := c.beginOperation(ctx, noteOperationTimeout)
	if err != nil {
		return err
	}
	defer done()
	c.aiPolicyMu.Lock()
	if err := opCtx.Err(); err != nil {
		c.aiPolicyMu.Unlock()
		return err
	}
	c.aiPolicyEpoch++
	c.invalidateNoteProcessing()
	// Do not use NotifyMemoryChanging: model consent is independent of the
	// encrypted memory epoch, source caches, and their mutation notifications.
	cancels := c.askCancellations()
	for _, cancel := range cancels {
		cancel()
	}
	err = c.localAI.Configure(opCtx, settings, credential...)
	c.aiPolicyMu.Unlock()
	// A rejected configuration leaves the previously saved policy in effect.
	// Re-evaluate accepted work under whichever policy is current now.
	c.resumeNoteProcessing()
	return err
}
