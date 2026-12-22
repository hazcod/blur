//go:build windows

package localzone

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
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

// The machine running the tests is in one zone, often UTC. These are the
// answers for zones people are in, whichever zone that machine is set to.
func TestWindowsZoneNamesBecomeIANANames(t *testing.T) {
	for _, tc := range []struct{ zone, country, want string }{
		{"Romance Standard Time", "BE", "Europe/Brussels"},
		{"Romance Standard Time", "FR", "Europe/Paris"},
		{"W. Europe Standard Time", "NL", "Europe/Amsterdam"},
		{"GMT Standard Time", "GB", "Europe/London"},
		{"Pacific Standard Time", "US", "America/Los_Angeles"},
		{"Tokyo Standard Time", "JP", "Asia/Tokyo"},
		// No country, or one the zone does not cover: the zone's main city.
		{"Romance Standard Time", "", "Europe/Paris"},
		{"Pacific Standard Time", "BE", "America/Los_Angeles"},
	} {
		if got := ianaZone(tc.zone, tc.country); got != tc.want {
			t.Errorf("%q in country %q is %q, want %q", tc.zone, tc.country, got, tc.want)
		}
	}
}

func TestAnUnknownWindowsZoneHasNoIANAName(t *testing.T) {
	for _, zone := range []string{"", "No Such Standard Time"} {
		if got := ianaZone(zone, "BE"); got != "" {
			t.Errorf("%q is %q, want no zone", zone, got)
		}
	}
}

// Every name the system can give for a zone must be one Blur can load, or the
// lookup would end in the question it is there to avoid. India's is the one
// most people would meet: ICU still calls it by its older name.
func TestTheNamesWindowsGivesLoad(t *testing.T) {
	for _, tc := range []struct{ zone, country string }{
		{"India Standard Time", "IN"},
		{"Nepal Standard Time", "NP"},
		{"SE Asia Standard Time", "VN"},
		{"FLE Standard Time", "UA"},
		{"Argentina Standard Time", "AR"},
		{"US Eastern Standard Time", "US"},
		{"Greenland Standard Time", "GL"},
		{"Myanmar Standard Time", "MM"},
	} {
		if got := ianaZone(tc.zone, tc.country); !isZone(got) {
			t.Errorf("%q in country %q is %q, which does not load", tc.zone, tc.country, got)
		}
	}
}

func TestTheBiasFollowsTheSeasonWindowsReports(t *testing.T) {
	// Brussels as Windows describes it: an hour ahead of UTC, two in summer.
	info := dynamicTimeZoneInformation{Bias: -60, StandardBias: 0, DaylightBias: -60}
	for _, tc := range []struct {
		state uint32
		want  int
	}{
		{windows.TIME_ZONE_ID_UNKNOWN, -60},
		{windows.TIME_ZONE_ID_STANDARD, -60},
		{windows.TIME_ZONE_ID_DAYLIGHT, -120},
	} {
		if got := currentBias(tc.state, &info); got != tc.want {
			t.Errorf("bias in state %d = %d minutes, want %d", tc.state, got, tc.want)
		}
	}
}

func TestAZoneIsOnlyUsedWhereItKeepsTheMachinesClock(t *testing.T) {
	load := func(name string) *time.Location {
		zone, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		return zone
	}
	brussels, tokyo := load("Europe/Brussels"), load("Asia/Tokyo")
	winter := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	summer := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	const hour = 3600
	for _, tc := range []struct {
		name         string
		zone         *time.Location
		now          time.Time
		offset       int
		neverChanges bool
		want         bool
	}{
		{"Brussels in winter", brussels, winter, 1 * hour, false, true},
		{"Brussels in summer", brussels, summer, 2 * hour, false, true},
		{"a clock an hour off the zone", brussels, summer, 1 * hour, false, false},
		{"a clock that never changes, in a zone that does", brussels, winter, 1 * hour, true, false},
		{"a clock that never changes, in a zone that does not either", tokyo, winter, 9 * hour, true, true},
	} {
		if got := keepsTheClock(tc.zone, tc.now, tc.offset, tc.neverChanges); got != tc.want {
			t.Errorf("%s: keeps the clock = %t, want %t", tc.name, got, tc.want)
		}
	}
}
