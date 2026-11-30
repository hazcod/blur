package client

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hazcod/blur/internal/model"
	"github.com/hazcod/blur/internal/search"
	"github.com/hazcod/blur/internal/storage/durable"
)

func TestAskFailuresDoNotBlameAppleWithoutEvidence(t *testing.T) {
	for _, tc := range []struct {
		err  error
		kind string
		word string
	}{
		{fmt.Errorf("private details: %w", search.ErrIndexUnavailable), "index_unavailable", "search"},
		{fmt.Errorf("private details: %w", search.ErrIndexBudget), "index_budget", "search"},
		{context.Canceled, "cancelled", "cancel"},
		{ErrMemoryChanging, "memory_changing", "memory"},
		{durable.ErrDeletionPending, "deletion_pending", "deletion"},
		{context.DeadlineExceeded, "deadline", "too long"},
		{errors.New("private details"), "unknown", "could not"},
	} {
		msg := askErrorMessage(tc.err, ProviderApple)
		if strings.Contains(strings.ToLower(msg), "apple") || strings.Contains(msg, "private details") || !strings.Contains(strings.ToLower(msg), tc.word) {
			t.Errorf("unattributed error %q got misleading message %q", tc.kind, msg)
		}
		if got := askFailureKind(tc.err); got != tc.kind {
			t.Errorf("kind = %q, want %q", got, tc.kind)
		}
	}
	if strings.Contains(strings.ToLower(askErrorMessage(ErrMemoryChanging, ProviderApple)), "prun") {
		t.Fatal("memory contention was misreported as pruning")
	}
	if got := askFailureKind(model.ErrAppleInvalidOutput); got != "invalid_response" {
		t.Errorf("Apple invalid output kind = %q", got)
	}
	if got := askFailureKind(nil); got != "none" {
		t.Errorf("nil kind = %q", got)
	}
	if got := askErrorMessage(model.ErrAppleUnavailable, ProviderApple); !strings.Contains(got, "Apple") {
		t.Errorf("specific Apple error lost: %q", got)
	}
}

type changingAskStorageCode struct{ calls int }

func (e *changingAskStorageCode) Error() string { return "private" }
func (e *changingAskStorageCode) SafeFailureCode() string {
	e.calls++
	if e.calls == 1 {
		return "corrupt"
	}
	return "private"
}
func TestAskStorageDiagnosticReadsCodeOnce(t *testing.T) {
	err := &changingAskStorageCode{}
	if got := askFailureKind(err); got != "storage_corrupt" || err.calls != 1 {
		t.Fatalf("diagnostic leaked or re-read code: %q (%d calls)", got, err.calls)
	}
}
