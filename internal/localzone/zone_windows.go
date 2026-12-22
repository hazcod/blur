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
// put the clock somewhere else than Windows has it now, which happens when
// automatic daylight saving adjustment is switched off. The caller then keeps
// the fixed offset it already had.
func systemName(now time.Time) string {
	if procGetDynamicTimeZoneInformation.Find() != nil || procGetTimeZoneIDForWindowsID.Find() != nil {
		return ""
	}
	var info dynamicTimeZoneInformation
	state, _, _ := procGetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&info)))
	if uint32(state) == timeZoneIDInvalid {
		return ""
	}
	keyLength := 0
	for keyLength < len(info.TimeZoneKeyName) && info.TimeZoneKeyName[keyLength] != 0 {
		keyLength++
	}
	if keyLength == 0 {
		return ""
	}
	// Without a country the table gives its default city for the zone.
	var region unsafe.Pointer
	if country := userCountry(); country != nil {
		region = unsafe.Pointer(&country[0])
	}
	var name [128]uint16
	var status int32 // UErrorCode: zero or a warning below it, an error above it.
	length, _, _ := procGetTimeZoneIDForWindowsID.Call(
		uintptr(unsafe.Pointer(&info.TimeZoneKeyName[0])), uintptr(keyLength),
		uintptr(region),
		uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)),
		uintptr(unsafe.Pointer(&status)))
	if status > 0 || int32(length) <= 0 || int(int32(length)) > len(name) {
		return ""
	}
	id := windows.UTF16ToString(name[:int32(length)])
	zone, err := time.LoadLocation(id)
	if err != nil {
		return ""
	}
	bias := info.Bias
	switch uint32(state) {
	case windows.TIME_ZONE_ID_STANDARD:
		bias += info.StandardBias
	case windows.TIME_ZONE_ID_DAYLIGHT:
		bias += info.DaylightBias
	}
	if _, offset := now.In(zone).Zone(); offset != -int(bias)*60 {
		return ""
	}
	return id
}

// userCountry returns the user's two-letter country code, ending in a zero
// byte, or nil when Windows gives a wider region or none.
func userCountry() []byte {
	if procGetUserDefaultGeoName.Find() != nil {
		return nil
	}
	var name [16]uint16
	// The count includes the terminating zero.
	count, _, _ := procGetUserDefaultGeoName.Call(uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	if count != 3 {
		return nil
	}
	country := make([]byte, 3)
	for i := range 2 {
		if name[i] < 'A' || name[i] > 'Z' {
			return nil
		}
		country[i] = byte(name[i])
	}
	return country
}
