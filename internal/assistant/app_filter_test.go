package assistant

import (
	"slices"
	"testing"
)

func TestResolveAppFilterReadsNamesAsQuestionsDo(t *testing.T) {
	known := []KnownApp{{ID: "com.example.writer", Name: "Field Writer"}, {ID: "app.example.com", Name: "app.example.com", Aliases: []string{"example"}, Domain: true}}
	for _, tc := range []struct {
		name          string
		apps, domains []string
	}{
		{name: "Mail", apps: []string{"com.apple.mail"}},
		{name: "  slack ", apps: []string{"com.tinyspeck.slackmacgap"}},
		{name: "field  writer", apps: []string{"com.example.writer"}},
		{name: "com.apple.Mail", apps: []string{"com.apple.mail"}},
		{name: "example", domains: []string{"app.example.com"}},
		{name: "No Such App"},
		{name: "nonesuch"},
	} {
		apps, domains := ResolveAppFilter(tc.name, known)
		if !slices.Equal(apps, tc.apps) || !slices.Equal(domains, tc.domains) {
			t.Errorf("ResolveAppFilter(%q) = %v %v, want %v %v", tc.name, apps, domains, tc.apps, tc.domains)
		}
	}
}
