package durable

// SubscribeSourceErasure returns a coalescing, payload-free channel. Each
// subscriber owns its channel and must call the returned cancellation function.
// The signal only requests revalidation; it carries no user data.
func (s *Store) SubscribeSourceErasure() (<-chan struct{}, func()) {
	if s == nil || s.state == nil {
		return nil, func() {}
	}
	state := s.state
	state.sourceErasureSubscribersMu.Lock()
	defer state.sourceErasureSubscribersMu.Unlock()
	if state.chronicleOriginClosed.Load() {
		return nil, func() {}
	}
	ch := make(chan struct{}, 1)
	if state.sourceErasureSubscribers == nil {
		state.sourceErasureSubscribers = make(map[chan struct{}]struct{})
	}
	state.sourceErasureSubscribers[ch] = struct{}{}
	return ch, func() {
		state.sourceErasureSubscribersMu.Lock()
		defer state.sourceErasureSubscribersMu.Unlock()
		if _, ok := state.sourceErasureSubscribers[ch]; ok {
			delete(state.sourceErasureSubscribers, ch)
			close(ch)
		}
	}
}

// Called after the source fence changes. Non-blocking sends cannot execute a
// subscriber callback, even when the caller holds a store publication lock.
func (s *storeState) notifySourceErasureSubscribers() {
	s.sourceErasureSubscribersMu.Lock()
	defer s.sourceErasureSubscribersMu.Unlock()
	for ch := range s.sourceErasureSubscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *storeState) closeSourceErasureSubscribers() {
	s.sourceErasureSubscribersMu.Lock()
	defer s.sourceErasureSubscribersMu.Unlock()
	for ch := range s.sourceErasureSubscribers {
		close(ch)
		delete(s.sourceErasureSubscribers, ch)
	}
}
