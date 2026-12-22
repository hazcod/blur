package localzone

import (
	"path/filepath"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func systemCalls(name string) func(time.Time) string {
	return func(time.Time) string { return name }
}

func noZoneLink(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "localtime")
}

// Where no zoneinfo link names the zone, as on Windows, the system is asked.
func TestTheSystemNamesTheZoneWhereNoLinkDoes(t *testing.T) {
	if got := resolve("", noZoneLink(t), systemCalls("Europe/Brussels"), testNow); got != "Europe/Brussels" {
		t.Fatalf("zone = %q, want the name the system gave", got)
	}
}

func TestAnExplicitTZComesBeforeTheSystemName(t *testing.T) {
	if got := resolve("Asia/Tokyo", noZoneLink(t), systemCalls("Europe/Brussels"), testNow); got != "Asia/Tokyo" {
		t.Fatalf("zone = %q, want the explicit TZ", got)
	}
}

// A name that is no IANA zone must not be stored: nothing could load it later.
func TestASystemNameThatIsNoZoneIsNotUsed(t *testing.T) {
	link := noZoneLink(t)
	want := Resolve("", link, testNow)
	for _, name := range []string{"", "Local", "Romance Standard Time", "Not/AZone"} {
		if got := resolve("", link, systemCalls(name), testNow); got != want {
			t.Fatalf("system name %q gave zone %q, want the offset form %q", name, got, want)
		}
	}
}

// Resolve reads only what it is given, so its answer does not depend on the
// machine it runs on.
func TestResolveDoesNotAskTheSystem(t *testing.T) {
	link := noZoneLink(t)
	if got, want := Resolve("", link, testNow), resolve("", link, nil, testNow); got != want {
		t.Fatalf("Resolve = %q, want %q", got, want)
	}
}
