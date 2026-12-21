package client

import "testing"

func TestCoverageNoticeIsCalmWhenOnlyMatchingLinesAreQuoted(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		limited, recap, partial, excerpt bool
		want                             string
	}{
		{name: "nothing limited", want: ""},
		{name: "matching lines only", limited: true, excerpt: true, want: matchingLinesNotice},
		{name: "evidence left out", limited: true, want: selectedPassageCoverageNotice},
		{name: "sampled recap", limited: true, recap: true, want: recapCoverageNotice},
		{name: "part of the page saved", limited: true, partial: true, excerpt: true, want: partialCaptureCoverageNotice},
	} {
		if got := answerCoverageNotice(tc.limited, tc.recap, tc.partial, tc.excerpt); got != tc.want {
			t.Errorf("%s: notice %q, want %q", tc.name, got, tc.want)
		}
	}
}
