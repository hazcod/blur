package assistant

import (
	"context"
	"strings"
	"testing"
)

func TestAskDoesNotInferWordsOccurredWithinCrossingRecording(t *testing.T) {
	uncertainID := strings.Repeat("a", 64)
	preciseID := strings.Repeat("b", 64)
	uncertain := Evidence{SourceID: uncertainID, Text: "Cobalt rollout owner is Mira.", TimeScopeUncertain: true}
	precise := Evidence{SourceID: preciseID, Text: "The Cobalt rollout was scheduled for Friday."}
	for _, tc := range []struct {
		name      string
		evidence  []Evidence
		cited     string
		calls     int
		wantQuote bool
	}{
		{"all uncertain", []Evidence{uncertain}, uncertainID, 0, true},
		{"mixed cites uncertain", []Evidence{uncertain, precise}, uncertainID, 1, true},
		{"mixed cites precise", []Evidence{uncertain, precise}, preciseID, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &testRetriever{evidence: tc.evidence}
			g := &testGenerator{answer: ModelAnswer{Text: "Mira spoke on November 21.", SourceIDs: []string{tc.cited}}}
			result, err := NewService(r, g, testCounter{tokens: 100}, 8192).Ask(context.Background(), "What did we say about the Cobalt rollout on November 21?")
			if err != nil {
				t.Fatal(err)
			}
			if g.calls != tc.calls {
				t.Fatalf("model calls = %d, want %d", g.calls, tc.calls)
			}
			if tc.wantQuote {
				if strings.Contains(result.Answer.Text, "Mira spoke on November 21") || !strings.Contains(result.Answer.Text, "Cobalt rollout owner is Mira") || !strings.Contains(result.Answer.Text, timeScopeUncertainCopy) || !result.CoverageLimited || len(result.Sources) != 1 || result.Sources[0].SourceID != uncertainID {
					t.Fatalf("uncertain recording was not quoted with its timing caveat: %+v", result)
				}
			} else if result.Answer.Text != "Mira spoke on November 21." || len(result.Sources) != 1 || result.Sources[0].SourceID != preciseID {
				t.Fatalf("precisely cited answer changed: %+v", result)
			}
		})
	}
}
