//go:build windows

package localzone

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                          = windows.NewLazySystemDLL("kernel32.dll")
	procGetDynamicTimeZoneInformation = kernel32.NewProc("GetDynamicTimeZoneInformation")
	procGetUserDefaultGeoName         = kernel32.NewProc("GetUserDefaultGeoName")

	// Windows has shipped ICU as a system library since version 1903. It
	// holds the table from Windows zone names to IANA ones.
	icu                           = windows.NewLazySystemDLL("icu.dll")
	procGetTimeZoneIDForWindowsID = icu.NewProc("ucal_getTimeZoneIDForWindowsID")
)

// timeZoneIDInvalid is TIME_ZONE_ID_INVALID, the answer of a failed request.
const timeZoneIDInvalid = 0xFFFFFFFF

// dynamicTimeZoneInformation is DYNAMIC_TIME_ZONE_INFORMATION. A bias is in
// minutes: local time plus the bias gives UTC.
type dynamicTimeZoneInformation struct {
	Bias                        int32
	StandardName                [32]uint16
	StandardDate                windows.Systemtime
	StandardBias                int32
	DaylightName                [32]uint16
	DaylightDate                windows.Systemtime
	DaylightBias                int32
	TimeZoneKeyName             [128]uint16
	DynamicDaylightTimeDisabled uint8
}

// systemName asks Windows which zone the machine is in ("Romance Standard
// Time") and the system's ICU which IANA zone that is for the user's country
// ("Europe/Brussels"). It reads the setting afresh on every call, so a change
// while the app runs is followed.
//
// It returns "" when Windows cannot say, and also when the named zone would
// put the clock somewhere else than Windows has it. The caller then keeps the
// fixed offset it already had.
func systemName(now time.Time) string {
	if procGetDynamicTimeZoneInformation.Find() != nil {
		return ""
	}
	var info dynamicTimeZoneInformation
	state, _, _ := procGetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&info)))
	if uint32(state) == timeZoneIDInvalid {
		return ""
	}
	id := ianaZone(windows.UTF16ToString(info.TimeZoneKeyName[:]), userCountry())
	if id == "" {
		return ""
	}
	zone, err := time.LoadLocation(id)
	if err != nil {
		return ""
	}
	offset := -currentBias(uint32(state), &info) * 60
	if !keepsTheClock(zone, now, offset, info.DynamicDaylightTimeDisabled != 0) {
		return ""
	}
	return id
}

// ianaZone asks the system's ICU which IANA zone a Windows zone name stands
// for in a country: "Romance Standard Time" is Europe/Brussels in Belgium and
// Europe/Paris in France. Without a country, or for one the zone does not
// cover, ICU gives the zone's main city. The answer is "" for a name ICU does
// not know.
func ianaZone(windowsZone, country string) string {
	if windowsZone == "" || procGetTimeZoneIDForWindowsID.Find() != nil {
		return ""
	}
	zone, err := windows.UTF16FromString(windowsZone)
	if err != nil {
		return ""
	}
	// ICU takes the country as a C string, and no country as a null pointer.
	var region unsafe.Pointer
	if country != "" {
		code, err := windows.BytePtrFromString(country)
		if err != nil {
			return ""
		}
		region = unsafe.Pointer(code)
	}
	var name [128]uint16
	var status int32 // UErrorCode: zero or a warning below it, an error above it.
	length, _, _ := procGetTimeZoneIDForWindowsID.Call(
		uintptr(unsafe.Pointer(&zone[0])), uintptr(len(zone)-1),
		uintptr(region),
		uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)),
		uintptr(unsafe.Pointer(&status)))
	if status > 0 || int32(length) <= 0 || int(int32(length)) > len(name) {
		return ""
	}
	return windows.UTF16ToString(name[:int32(length)])
}

// currentBias is how many minutes Windows has local time behind UTC now: the
// zone's bias, plus that of the season the machine is in.
func currentBias(state uint32, info *dynamicTimeZoneInformation) int {
	bias := info.Bias
	switch state {
	case windows.TIME_ZONE_ID_STANDARD:
		bias += info.StandardBias
	case windows.TIME_ZONE_ID_DAYLIGHT:
		bias += info.DaylightBias
	}
	return int(bias)
}

// keepsTheClock reports whether a zone has the clock where the machine has it:
// offset seconds ahead of UTC now. A machine that never changes its clock
// (automatic daylight saving adjustment is switched off) is only in a zone
// that stays there for the year ahead as well.
func keepsTheClock(zone *time.Location, now time.Time, offset int, neverChanges bool) bool {
	weeks := 0
	if neverChanges {
		weeks = 53
	}
	for week := 0; week <= weeks; week++ {
		if _, got := now.Add(time.Duration(week) * 7 * 24 * time.Hour).In(zone).Zone(); got != offset {
			return false
		}
	}
	return true
}

// userCountry returns the two-letter code of the country the user has set, or
// "" when Windows gives a wider region or none.
func userCountry() string {
	if procGetUserDefaultGeoName.Find() != nil {
		return ""
	}
	var name [16]uint16
	// The count includes the terminating zero.
	count, _, _ := procGetUserDefaultGeoName.Call(uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	if count != 3 {
		return ""
	}
	for _, letter := range name[:2] {
		if letter < 'A' || letter > 'Z' {
			return ""
		}
	}
	return string([]byte{byte(name[0]), byte(name[1])})
}
