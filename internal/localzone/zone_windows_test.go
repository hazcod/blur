//go:build windows

package localzone

import (
	"testing"
	"time"
)

// Windows itself names the machine's zone: no TZ variable and no question to
// the user are needed.
func TestWindowsNamesItsOwnZone(t *testing.T) {
	now := time.Now()
	name := systemName(now)
	if name == "" {
		t.Fatal("Windows gave no IANA name for the machine's zone")
	}
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("Windows named the zone %q, which does not load: %v", name, err)
	}
	_, want := now.Zone()
	if _, got := now.In(zone).Zone(); got != want {
		t.Fatalf("zone %q is %d seconds from UTC now, the machine's clock is %d", name, got, want)
	}
	t.Logf("Windows names this machine's zone %q", name)
}

func TestNameUsesTheZoneWindowsNames(t *testing.T) {
	t.Setenv("TZ", "")
	want := systemName(time.Now())
	if got := Name(); got != want || !isZone(got) {
		t.Fatalf("Name() = %q, want the zone Windows names, %q", got, want)
	}
}

func TestAnExplicitTZStillComesFirstOnWindows(t *testing.T) {
	t.Setenv("TZ", "Asia/Tokyo")
	if got := Name(); got != "Asia/Tokyo" {
		t.Fatalf("Name() = %q, want the explicit TZ", got)
	}
}
