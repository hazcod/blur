package assistant

import (
	"slices"
	"testing"
	"time"
)

func TestReadingHistorySeparatesVerbFromTopic(t *testing.T) {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	apps := []KnownApp{{ID: "hln.be", Name: "hln.be", Domain: true}}
	for _, tc := range []struct {
		question  string
		kind      Kind
		terms     []string
		domains   []string
		matchOnly bool
	}{
		{"what did I read?", KindCapture, nil, nil, false},
		{"what did I just read on HLN today?", KindCapture, nil, []string{"hln.be"}, false},
		{"what have I been reading about TLS?", KindLookup, []string{"tls"}, nil, true},
		{"what did I read about read receipts?", KindLookup, []string{"read", "receipts"}, nil, true},
	} {
		p, err := PlanQuestion(tc.question, now, apps)
		if err != nil || p.Kind != tc.kind || !slices.Equal(p.Terms, tc.terms) || !slices.Equal(p.Domains, tc.domains) || p.MatchOnly != tc.matchOnly {
			t.Errorf("%q: %+v err=%v", tc.question, p, err)
		}
	}
}
