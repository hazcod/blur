package assistant

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestEmptyRetrievalReportsSuccessfulNoEvidenceWithoutModel(t *testing.T) {
	var logs bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prior)
	generator := &testGenerator{}
	result, err := NewService(&testRetriever{}, generator, testCounter{tokens: 1}, 8192).AskWithHistoryMode(context.Background(), "What do you remember about the synthetic meeting?", nil, "memory")
	if err != nil || !result.Answer.InsufficientEvidence || generator.calls != 0 {
		t.Fatalf("empty retrieval = %+v, model calls %d, err %v", result, generator.calls, err)
	}
	if log := logs.String(); !strings.Contains(log, "stage=evidence_check") || !strings.Contains(log, "evidence_count=0") || !strings.Contains(log, "ok=true") {
		t.Fatalf("no-evidence log is ambiguous: %q", log)
	}
}

type failingAskDiagnosticRetriever struct{}

func (failingAskDiagnosticRetriever) Retrieve(context.Context, string) ([]Evidence, error) {
	return nil, errors.New("private synthetic retrieval details")
}

func TestRetrievalFailureIsNotReportedAsAnEmptyResult(t *testing.T) {
	var logs bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prior)
	_, err := NewService(failingAskDiagnosticRetriever{}, nil, nil, 8192).AskWithHistoryMode(context.Background(), "What do you remember about the synthetic meeting?", nil, "memory")
	if err == nil {
		t.Fatal("retrieval failure was swallowed")
	}
	if log := logs.String(); !strings.Contains(log, "stage=retrieval") || !strings.Contains(log, "evidence_count=-1") || !strings.Contains(log, "ok=false") || strings.Contains(log, "private synthetic") {
		t.Fatalf("retrieval failure diagnostic = %q", log)
	}
}
