// Package localzone resolves stable zone names for local calendar projections.
package localzone

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Name uses the same machine zone for note saves, Today, and reminders.
func Name() string {
	return resolve(os.Getenv("TZ"), "/etc/localtime", systemName, time.Now())
}

// Resolve accepts an explicit valid TZ or the system zoneinfo symlink, then
// returns the existing fixed-offset fallback when no IANA name is available.
func Resolve(tzEnv, localtimePath string, now time.Time) string {
	return resolve(tzEnv, localtimePath, nil, now)
}

// resolve also asks the system for its zone when neither names one. macOS and
// Linux name theirs through the symlink; Windows has to be asked.
func resolve(tzEnv, localtimePath string, system func(time.Time) string, now time.Time) string {
	if name := strings.TrimPrefix(tzEnv, ":"); isZone(name) {
		return name
	}
	if target, err := os.Readlink(localtimePath); err == nil {
		target = strings.ReplaceAll(target, `\`, "/")
		const marker = "zoneinfo/"
		if i := strings.LastIndex(target, marker); i >= 0 {
			if name := target[i+len(marker):]; isZone(name) {
				return name
			}
		}
	}
	if system != nil {
		if name := system(now); isZone(name) {
			return name
		}
	}
	abbreviation, offset := now.In(time.Local).Zone()
	sign := '+'
	if offset < 0 {
		sign, offset = '-', -offset
	}
	return fmt.Sprintf("%s%c%02d%02d", abbreviation, sign, offset/3600, offset%3600/60)
}

// isZone reports whether name is an IANA zone that can be loaded again later.
// "Local" loads, but means a different zone on every machine.
func isZone(name string) bool {
	if name == "" || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}
