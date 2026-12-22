package localapi

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestEndpointDescriptors(t *testing.T) {
	valid := []EndpointDescriptor{{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}, {Kind: EndpointUnix, Address: "/Users/alice/Library/Group Containers/ABC.group.sh.blur/b/s"}, {Kind: EndpointNamedPipe, Address: `\\.\pipe\blur-user-alice-main`}}
	for _, e := range valid {
		if err := e.Validate(); err != nil {
			t.Fatalf("%+v: %v", e, err)
		}
		if !e.RequiresUserOnlyAccess() || !e.RequiresPeerEvidence() {
			t.Fatal("security requirements absent")
		}
	}
	invalid := []EndpointDescriptor{{}, {Kind: "tcp", Address: "127.0.0.1:1"}, {Kind: EndpointUnix, Address: "relative"}, {Kind: EndpointUnix, Address: "/tmp/../socket"}, {Kind: EndpointUnix, Address: "/tmp/blur\n/socket"}, {Kind: EndpointUnix, Address: "/"}, {Kind: EndpointNamedPipe, Address: `\\.\pipe\othere`}, {Kind: EndpointNamedPipe, Address: `\\.\pipe\blur-user-alice-..`}, {Kind: EndpointNamedPipe, Address: `\\.\pipe\blur-user-alice/name`}}
	for _, e := range invalid {
		if err := e.Validate(); !errors.Is(err, ErrInvalidEndpoint) {
			t.Fatalf("accepted %+v: %v", e, err)
		}
	}
}

func TestMemoryTransportRoundTripCopiesAndBounds(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	client, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(client.Close)
	server, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(server.Close)
	message := []byte("ping")
	if err := client.Send(ctx, message); err != nil {
		t.Fatal(err)
	}
	message[0] = 'x'
	got, err := server.Receive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "ping" {
		t.Fatalf("got %q", got)
	}
	got[0] = 'x'
	if err := server.Send(ctx, []byte("pong")); err != nil {
		t.Fatal(err)
	}
	got, err = client.Receive(ctx)
	if err != nil || string(got) != "pong" {
		t.Fatalf("got %q, %v", got, err)
	}
	if err := client.Send(ctx, bytes.Repeat([]byte{'a'}, 5)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversize: %v", err)
	}
}

func TestMemoryTransportRejectsDuplicateUnknownCancelAndClose(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	if _, err := m.Dial(ctx, e); !errors.Is(err, ErrEndpointUnavailable) {
		t.Fatalf("unknown: %v", err)
	}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Listen(ctx, e); !errors.Is(err, ErrEndpointInUse) {
		t.Fatalf("duplicate: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.Dial(cancelled, e); !errors.Is(err, ErrCanceled) {
		t.Fatalf("dial cancellation: %v", err)
	}
	if _, err := l.Accept(cancelled); !errors.Is(err, ErrCanceled) {
		t.Fatalf("accept cancellation: %v", err)
	}
	c, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	s, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Send(cancelled, []byte("x")); !errors.Is(err, ErrCanceled) {
		t.Fatalf("send cancellation: %v", err)
	}
	if _, err := s.Receive(cancelled); !errors.Is(err, ErrCanceled) {
		t.Fatalf("receive cancellation: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.Send(ctx, []byte("x")); !errors.Is(err, ErrClosed) {
		t.Fatalf("send after close: %v", err)
	}
	if err := c.Send(ctx, []byte("oversized")); !errors.Is(err, ErrClosed) {
		t.Fatalf("send after close oversized: %v", err)
	}
	if _, err := l.Accept(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("accept after close: %v", err)
	}
	if _, err := m.Dial(ctx, e); !errors.Is(err, ErrEndpointUnavailable) {
		t.Fatalf("dial after close: %v", err)
	}
	_ = s.Close()
	_ = c.Close()
}

func TestMemoryTransportConcurrentClientsNoLeak(t *testing.T) {
	ctx := context.Background()
	before := runtime.NumGoroutine()
	m := NewMemoryTransport(8, 32)
	e := EndpointDescriptor{Kind: EndpointNamedPipe, Address: `\\.\pipe\blur-user-alice-main`}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	servers := make([]LocalConn, 0, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := m.Dial(ctx, e)
			if err != nil {
				t.Error(err)
				return
			}
			defer func(close func() error) { _ = close() }(c.Close)
			if err := c.Send(ctx, []byte("x")); err != nil {
				t.Error(err)
			}
			if _, err := c.Receive(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	for i := 0; i < 16; i++ {
		s, err := l.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Receive(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.Send(ctx, []byte("ack")); err != nil {
			t.Fatal(err)
		}
		servers = append(servers, s)
	}
	wg.Wait()
	for _, s := range servers {
		_ = s.Close()
	}
	_ = l.Close()
	after := runtime.NumGoroutine()
	if after > before+2 {
		t.Fatalf("goroutines before=%d after=%d", before, after)
	}
}

func TestMemoryTransportNilContextIsRejected(t *testing.T) {
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	if _, err := m.Listen(nil, e); !errors.Is(err, ErrCanceled) { //nolint:staticcheck // Verify that the API rejects a nil context.
		t.Fatalf("nil listen: %v", err)
	}
	if _, err := m.Dial(nil, e); !errors.Is(err, ErrCanceled) { //nolint:staticcheck // Verify that the API rejects a nil context.
		t.Fatalf("nil dial: %v", err)
	}
	l, err := m.Listen(context.Background(), e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	if _, err := l.Accept(nil); !errors.Is(err, ErrCanceled) { //nolint:staticcheck // Verify that the API rejects a nil context.
		t.Fatalf("nil accept: %v", err)
	}
}

func TestMemoryTransportReleasesClosedConnections(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	listener, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(listener.Close)
	l := listener.(*memoryListener)
	for i := 0; i < 20; i++ {
		client, err := m.Dial(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		server, err := l.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = client.Close()
		_ = server.Close()
	}
	l.mu.Lock()
	count := len(l.links)
	l.mu.Unlock()
	if count != 0 {
		t.Fatalf("retained %d closed connections", count)
	}
}

func TestMemoryTransportBlockedOperationsUnblock(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	client, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	server, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Send(ctx, []byte("one")); err != nil {
		t.Fatal(err)
	}
	blockedCtx, cancel := context.WithCancel(ctx)
	sent := make(chan error, 1)
	go func() { sent <- client.Send(blockedCtx, []byte("two")) }()
	cancel()
	if err := <-sent; !errors.Is(err, ErrCanceled) {
		t.Fatalf("blocked send: %v", err)
	}
	if got, err := server.Receive(ctx); err != nil || string(got) != "one" {
		t.Fatalf("queued frame %q: %v", got, err)
	}
	_ = client.Close()
	_ = server.Close()
	accepted := make(chan error, 1)
	go func() { _, err := l.Accept(ctx); accepted <- err }()
	_ = l.Close()
	if err := <-accepted; !errors.Is(err, ErrClosed) {
		t.Fatalf("blocked accept: %v", err)
	}

	l2, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	dialed := make(chan error, 1)
	go func() { _, err := m.Dial(ctx, e); dialed <- err }()
	_ = l2.Close()
	if err := <-dialed; !errors.Is(err, ErrEndpointUnavailable) {
		t.Fatalf("blocked dial: %v", err)
	}
	_ = queued.Close()
}

func TestMemoryTransportClosedPendingClientsReleaseQueueCapacity(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	for i := 0; i < 4; i++ {
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		client, err := m.Dial(bounded, e)
		cancel()
		if err != nil {
			t.Fatalf("dial %d after closed pending client: %v", i, err)
		}
		_ = client.Close()
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	client, err := m.Dial(bounded, e)
	if err != nil {
		t.Fatalf("live dial: %v", err)
	}
	defer func(close func() error) { _ = close() }(client.Close)
	server, err := l.Accept(bounded)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(server.Close)
	if err := client.Send(bounded, []byte("live")); err != nil {
		t.Fatal(err)
	}
	if frame, err := server.Receive(bounded); err != nil || string(frame) != "live" {
		t.Fatalf("accepted dead client: %q, %v", frame, err)
	}
}

func TestMemoryTransportAcceptSkipsClosedPendingClients(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(2, 4)
	e := EndpointDescriptor{Kind: EndpointNamedPipe, Address: `\\.\pipe\blur-user-alice-main`}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	dead, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	_ = dead.Close()
	live, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(live.Close)
	server, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(server.Close)
	if err := live.Send(ctx, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if frame, err := server.Receive(ctx); err != nil || string(frame) != "ping" {
		t.Fatalf("accepted dead client: %q, %v", frame, err)
	}
}

func TestMemoryTransportCancelAndCloseRaceLeavesNoStalePending(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(1, 4)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/socket"}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	for i := 0; i < 64; i++ {
		first, err := m.Dial(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		waiting, cancelWaiting := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() {
			client, err := m.Dial(waiting, e)
			if client != nil {
				_ = client.Close()
			}
			result <- err
		}()
		start := make(chan struct{})
		closed := make(chan struct{})
		canceled := make(chan struct{})
		go func() { <-start; _ = first.Close(); close(closed) }()
		go func() { <-start; cancelWaiting(); close(canceled) }()
		close(start)
		<-closed
		<-canceled
		if err := <-result; err != nil && !errors.Is(err, ErrCanceled) {
			t.Fatalf("race dial: %v", err)
		}
		bounded, cancel := context.WithTimeout(ctx, time.Second)
		fresh, err := m.Dial(bounded, e)
		cancel()
		if err != nil {
			t.Fatalf("stale pending after race %d: %v", i, err)
		}
		_ = fresh.Close()
	}
}

// What a peer sent before it closed is still there to be read, as with a
// socket. The RPC server answers and closes at once, and a client that has
// not started reading by then must still get the answer.
func TestMemoryTransportDeliversWhatWasSentBeforeThePeerClosed(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(2, 16)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/sent-before-close"}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	client, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(client.Close)
	server, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{"first", "second"} {
		if err := server.Send(ctx, []byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"first", "second"} {
		got, err := client.Receive(ctx)
		if err != nil || string(got) != want {
			t.Fatalf("after the peer closed, read %q, %v; want %q", got, err, want)
		}
	}
	if _, err := client.Receive(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("read past what was sent: %v, want ErrClosed", err)
	}
	if err := client.Send(ctx, []byte("late")); !errors.Is(err, ErrClosed) {
		t.Fatalf("send to a peer that closed: %v, want ErrClosed", err)
	}
}

// A connection that closed its own end reads nothing more, whatever was
// waiting for it.
func TestMemoryTransportReadsNothingAfterItsOwnClose(t *testing.T) {
	ctx := context.Background()
	m := NewMemoryTransport(2, 16)
	e := EndpointDescriptor{Kind: EndpointUnix, Address: "/tmp/blur-user/own-close"}
	l, err := m.Listen(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(l.Close)
	client, err := m.Dial(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	server, err := l.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(server.Close)
	if err := server.Send(ctx, []byte("unread")); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := client.Receive(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("read %q, %v on a connection that closed its own end; want ErrClosed", got, err)
	}
}
