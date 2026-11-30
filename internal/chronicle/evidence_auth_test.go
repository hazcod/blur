package chronicle

import (
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/capture"
)

func TestEvidenceMatchesAuthenticatedSourceAfterRepeatedProjection(t *testing.T) {
	text := strings.Repeat("a", MaxEvidenceItemBytes*2)
	observation, err := capture.SanitizeObservation("reader.app", "", text, len(text)+1)
	if err != nil {
		t.Fatal(err)
	}
	source, err := capture.ObservationEvidence(observation)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := NewEvidence(observation, time.Now(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{MaxEvidenceItemBytes, MaxEvidenceItemBytes / 2, MaxEvidenceItemBytes / 4} {
		evidence = projectEvidence(evidence, limit)
		if !evidence.MatchesSource(source) {
			t.Fatalf("valid projection of %d bytes rejected", limit)
		}
	}
	evidence.excerpt.text = "x" + evidence.excerpt.text[1:]
	if evidence.MatchesSource(source) {
		t.Fatal("modified excerpt accepted")
	}
}
