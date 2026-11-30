package client

import (
	"strings"
	"testing"
)

func TestBackgroundWorkUnsupportedLanguageDiagnostic(t *testing.T) {
	const code = "model_unsupported_language"
	if got := backgroundStatusReason(code); got != code {
		t.Fatalf("status reason = %q, want %q", got, code)
	}
	if message := backgroundWorkProblem(code); !strings.Contains(message, "language") {
		t.Fatalf("language diagnostic missing: %q", message)
	}
	if got := backgroundStatusReason("private source detail"); got != "processing_failed" {
		t.Fatalf("unknown status escaped sanitization: %q", got)
	}
}
