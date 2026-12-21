package assistant

import (
	"fmt"
	"strings"
	"testing"
)

// Quoting the lines that match is not the same as leaving evidence out. Only
// the second deserves a warning that something may be missing.
func TestQuotingMatchingLinesIsNotReportedAsMissingEvidence(t *testing.T) {
	text := "Mail\nInbox  Sent  Drafts\nYour energy bill for October is ready. Amount due: 142,37 euro.\nKind regards"
	start := strings.Index(text, "Your energy")
	focused := Evidence{SourceID: strings.Repeat("a", 64), AppID: "com.apple.mail", Layer: LayerSource, Text: text, MatchStart: start, MatchEnd: strings.Index(text, "\nKind regards")}
	plan := Plan{Kind: KindLookup}

	got, err := quotedEvidenceAnswer("how much is my energy bill", plan, []Evidence{focused}, Diagnosis{}, ContextTokenLimit)
	if err != nil || !got.CoverageLimited || !got.ExcerptOnly {
		t.Fatalf("focused source: coverageLimited=%v excerptOnly=%v err=%v, want both true", got.CoverageLimited, got.ExcerptOnly, err)
	}

	whole := focused
	whole.MatchStart, whole.MatchEnd = 0, 0
	if got, err = quotedEvidenceAnswer("how much is my energy bill", plan, []Evidence{whole}, Diagnosis{}, ContextTokenLimit); err != nil || got.CoverageLimited || got.ExcerptOnly {
		t.Fatalf("whole source: coverageLimited=%v excerptOnly=%v err=%v, want neither", got.CoverageLimited, got.ExcerptOnly, err)
	}

	for name, change := range map[string]func(*Evidence, *Diagnosis){
		"search could not look everywhere":  func(_ *Evidence, d *Diagnosis) { d.SemanticIssue = "limited" },
		"only part of the page was saved":   func(item *Evidence, _ *Diagnosis) { item.Partial = true },
		"library details were not all read": func(_ *Evidence, d *Diagnosis) { d.LibraryRecallLimited = true },
	} {
		item, diagnosis := focused, Diagnosis{}
		change(&item, &diagnosis)
		got, err := quotedEvidenceAnswer("how much is my energy bill", plan, []Evidence{item}, diagnosis, ContextTokenLimit)
		if err != nil || !got.CoverageLimited || got.ExcerptOnly {
			t.Errorf("%s: coverageLimited=%v excerptOnly=%v err=%v, want a real coverage warning", name, got.CoverageLimited, got.ExcerptOnly, err)
		}
	}

	// A source that does not fit is left out, which is missing evidence.
	var many []Evidence
	for i := 0; i < MaxEvidenceItems+2; i++ {
		item := focused
		item.SourceID = fmt.Sprintf("%064x", i+1)
		many = append(many, item)
	}
	if got, err = quotedEvidenceAnswer("how much is my energy bill", plan, many, Diagnosis{}, ContextTokenLimit); err != nil || !got.CoverageLimited || got.ExcerptOnly || got.Omitted == 0 {
		t.Fatalf("omitted sources: coverageLimited=%v excerptOnly=%v omitted=%d err=%v, want a real coverage warning", got.CoverageLimited, got.ExcerptOnly, got.Omitted, err)
	}
}
