package assistant

import (
	"regexp"
	"strconv"
)

// AsksWhen reports a question whose answer is a day or a time: "when is the
// retest", "what time is the keynote", "what's the retest date", "hoe laat is
// de afspraak".
func AsksWhen(question string) bool {
	ws := splitWords(question)
	for i, w := range ws {
		switch w.s {
		case "when", "when's", "wanneer", "date", "datum", "deadline":
			return true
		case "time", "day", "laat", "dag":
			if i > 0 && hasWord(ws[i-1:i], "what", "which", "hoe", "welke") {
				return true
			}
		}
	}
	return false
}

var (
	// 14:42, 18u30, 9h15, 7 am, 5pm, 16 uur
	statedClock = regexp.MustCompile(`(?i)(?:^|[^\d:.,])(?:[01]?\d|2[0-3])(?::[0-5]\d|[uh][0-5]\d|\s?(?:am|pm|uur)\b)`)
	// 2026-11-27, 28/11, 28/11/2026
	statedDate = regexp.MustCompile(`(?:^|[^\d/])(?:\d{4}-\d{2}-\d{2}|\d{1,2}/\d{1,2}(?:/\d{2,4})?)(?:$|[^\d/])`)
)

var relativeDayWords = map[string]struct{}{
	"today": {}, "tomorrow": {}, "tonight": {}, "yesterday": {},
	"vandaag": {}, "morgen": {}, "overmorgen": {}, "vanavond": {}, "gisteren": {},
}

// StatesTime reports text that names a day or a clock time: a weekday, a month
// beside a day number, a date in figures, a clock time, or a word such as
// "tomorrow". It is the mark of a line that can answer "when".
func StatesTime(text string) bool {
	if statedClock.MatchString(text) || statedDate.MatchString(text) {
		return true
	}
	ws := splitWords(text)
	dayNumber := func(i int) bool {
		if i < 0 || i >= len(ws) {
			return false
		}
		n, err := strconv.Atoi(ws[i].s)
		return err == nil && n >= 1 && n <= 31
	}
	for i, w := range ws {
		name := w.s
		if english, dutch := dutchCalendarWords[name]; dutch {
			name = english
		}
		if _, day := weekdayWords[name]; day {
			return true
		}
		if _, relative := relativeDayWords[w.s]; relative {
			return true
		}
		if _, month := monthWords[name]; month && (dayNumber(i-1) || dayNumber(i+1)) {
			return true
		}
	}
	return false
}
