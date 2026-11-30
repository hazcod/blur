package chronicle

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/hazcod/blur/internal/model"
)

func TestWorkerStatusClassifiesAppleAndSummaryValidationFailures(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{ErrInvalid, "invalid_output"},
		{model.ErrAppleResponse, "invalid_output"},
		{model.ErrAppleRefused, "model_refused"},
		{model.ErrAppleConfig, "model_configuration"},
		{errors.New("private prompt or backend detail"), "processing_failed"},
	} {
		worker := &Worker{ctx: context.Background()}
		worker.recordAttempt(test.err)
		status := worker.Status()
		if status.LastErrorCode != test.code || status.LastErrorAt.IsZero() {
			t.Fatalf("closed classification=%s, want %s", status.LastErrorCode, test.code)
		}
	}
}

func TestRollupAppleFailuresUseClosedSpecificCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{model.ErrAppleInvalidOutput, "invalid_output"},
		{model.ErrAppleUnsupportedLanguage, "model_unsupported_language"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			handler := &captureHandler{}
			worker := &Worker{ctx: context.Background(), logger: slog.New(handler)}
			worker.recordRollupError(fmt.Errorf("PRIVATE SOURCE: %w", tc.err))
			if got := worker.Status().LastErrorCode; got != tc.code {
				t.Fatalf("status code = %q, want %q", got, tc.code)
			}
			if len(handler.records) != 1 || handler.records[0].Message != "chronicle rollup failed" {
				t.Fatal("missing rollup diagnostic")
			}
			seen := false
			handler.records[0].Attrs(func(a slog.Attr) bool {
				if a.Key == "code" && a.Value.String() == tc.code {
					seen = true
					return true
				}
				if a.Key != "result" || a.Value.String() != "failed" {
					t.Errorf("unexpected diagnostic attribute: %v", a)
				}
				return true
			})
			if !seen {
				t.Fatal("missing specific diagnostic code")
			}
		})
	}
}

func TestWorkerFailureLogContainsOnlyClosedDiagnosticCode(t *testing.T) {
	handler := &captureHandler{}
	worker := &Worker{logger: slog.New(handler)}
	worker.logJobError(errors.New("private source or backend detail"))
	if len(handler.records) != 1 || handler.records[0].Message != "chronicle job failed" {
		t.Fatal("failure diagnostic missing")
	}
	code := ""
	handler.records[0].Attrs(func(attribute slog.Attr) bool {
		if attribute.Key == "code" {
			code = attribute.Value.String()
		}
		if attribute.Key != "code" && (attribute.Key != "result" || attribute.Value.String() != "failed") {
			t.Fatal("raw backend detail escaped the closed diagnostic")
		}
		return true
	})
	if code != "processing_failed" {
		t.Fatal("unknown failure was not mapped to a closed code")
	}
}

func TestRollupCancellationAndSupersessionAreNotFailures(t *testing.T) {
	for _, err := range []error{context.Canceled, ErrGenerationSuperseded, model.ErrBackgroundPreempted} {
		t.Run(err.Error(), func(t *testing.T) {
			handler := &captureHandler{}
			worker := &Worker{ctx: context.Background(), logger: slog.New(handler)}
			worker.recordRollupError(fmt.Errorf("context: %w", err))
			if len(handler.records) != 0 || worker.Status().LastErrorCode != "" {
				t.Fatalf("normal interrupted work reported as failure: logs=%d status=%q", len(handler.records), worker.Status().LastErrorCode)
			}
		})
	}
}
