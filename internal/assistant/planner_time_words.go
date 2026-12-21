package assistant

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Everyday time wording: weekends, a clock time on a day, and "which apps"
// questions. Like the rest of the planner these are pure readings of the words.

var (
	// earlierWeekendCues always mean a weekend that is over. "afgelopen" and
	// "vorige" appear here too because search keeps the original Dutch words.
	earlierWeekendCues = map[string]struct{}{"last": {}, "previous": {}, "past": {}, "vorig": {}, "vorige": {}, "afgelopen": {}}
	nearestWeekendCues = map[string]struct{}{"this": {}, "dit": {}, "deze": {}}
	// A bare determiner names the weekend only when no noun follows it: "my
	// weekend" is a time, "my weekend trip" is a topic.
	bareWeekendCues  = map[string]struct{}{"my": {}, "the": {}, "our": {}, "mijn": {}, "het": {}, "ons": {}}
	weekendFollowers = map[string]struct{}{"and": {}, "in": {}, "on": {}, "at": {}, "so": {}, "again": {}, "like": {}, "with": {}, "please": {}, "gedaan": {}, "gezien": {}, "gelezen": {}, "gewerkt": {}, "en": {}}
)

// weekendScope reads "my weekend", "last weekend", "dit weekend" and similar as
// Saturday 00:00 up to Monday 00:00 local time.
func weekendScope(ws []word, now time.Time, allWords []word) (Scope, []string, bool) {
	for i := 1; i < len(ws); i++ {
		if ws[i].s != "weekend" {
			continue
		}
		cue := ws[i-1].s
		_, earlier := earlierWeekendCues[cue]
		_, nearest := nearestWeekendCues[cue]
		if !earlier && !nearest {
			if _, bare := bareWeekendCues[cue]; !bare {
				continue
			}
			if i+1 < len(ws) {
				if _, follows := weekendFollowers[ws[i+1].s]; !follows {
					continue
				}
			}
		}
		// "What did she say about this weekend" names a subject, not the time
		// something was on screen.
		if i > 1 && hasWord(ws[i-2:i-1], "about", "for", "voor") {
			continue
		}
		weekday := now.Weekday() != time.Saturday && now.Weekday() != time.Sunday
		// During the week "this weekend" is usually still to come, so only a
		// question about the past means the finished one.
		if weekday && !earlier && !asksAboutThePast(allWords) {
			continue
		}
		saturday := -((int(now.Weekday()) + 1) % 7)
		start, end, label := dayStart(now, saturday), dayStart(now, saturday+2), "last weekend"
		switch {
		case !weekday && earlier:
			start, end = dayStart(now, saturday-7), dayStart(now, saturday-5)
		case !weekday:
			end, label = now, "this weekend"
		}
		from, used := i-1, []string{cue, "weekend"}
		if i > 1 && hasWord(ws[i-2:i-1], "over", "during") {
			from, used = i-2, append(used, ws[i-2].s)
		}
		return Scope{Start: start, End: end, Label: label, Explicit: true}, calendarConsumedWords(ws, from, i+1, used, allWords), true
	}
	return Scope{}, nil, false
}

func asksAboutThePast(ws []word) bool {
	return hasSummaryWord(ws) || hasSeq(ws, "over", "the", "weekend") ||
		hasWord(ws, "did", "was", "were", "done", "happened", "saw", "seen", "worked", "watched", "gedaan", "gezien", "gelezen", "bekeken", "gewerkt", "geopend", "bezocht", "besproken", "deed")
}

var (
	clockToken = regexp.MustCompile(`^(\d{1,2})(?:(am|pm)|[uh](\d{2})?)?$`)
	clockTail  = regexp.MustCompile(`^(\d{2})(am|pm)?$`)
	// Words that may follow a bare number that tells the time. Anything else
	// ("about 2 invoices") is counting something.
	clockFollowers = map[string]struct{}{
		"yesterday": {}, "today": {}, "tonight": {}, "this": {}, "last": {}, "on": {}, "in": {}, "and": {},
		"morning": {}, "afternoon": {}, "evening": {},
	}
)

// ClockScopeWindow is how far either side of a named clock time a question looks.
const ClockScopeWindow = time.Hour

// clockScope narrows a scope that covers one day, or part of one, to the clock
// time the question names on it ("around 2pm yesterday", "rond 14 uur"). ws is
// every word of the question, because "14:00" and "p.m." look like search
// syntax and domains to the scope view; scopeWords says which cues are not
// quoted text or event-time wording.
func clockScope(question string, ws, scopeWords []word, scope Scope) (Scope, []string, bool) {
	// A night runs into the next morning; anything longer is not one day.
	if scope.IsZero() || scope.Label == ScopeJustNow || scope.End.After(dayStart(scope.Start, 1).Add(6*time.Hour)) {
		return scope, nil, false
	}
	original := func(i int) string { return strings.ToLower(question[ws[i].start:ws[i].end]) }
	gap := func(i int) string { return question[ws[i-1].end:ws[i].start] }
	for i := 0; i+1 < len(ws); i++ {
		if !hasWord(ws[i:i+1], "around", "about", "at", "rond", "omstreeks", "om") || !slices.ContainsFunc(scopeWords, func(w word) bool { return w.start == ws[i].start }) {
			continue
		}
		j := i + 1
		if hasWord(ws[j:j+1], "around", "about") && j+1 < len(ws) {
			j++
		}
		match := clockToken.FindStringSubmatch(ws[j].s)
		if match == nil {
			continue
		}
		hour, _ := strconv.Atoi(match[1])
		minute, _ := strconv.Atoi(match[3])
		meridiem := match[2]
		marked := ws[j].s != match[1]
		end := j + 1
		if !marked && end < len(ws) && (gap(end) == ":" || gap(end) == ".") {
			if tail := clockTail.FindStringSubmatch(ws[end].s); tail != nil {
				minute, _ = strconv.Atoi(tail[1])
				meridiem, marked, end = tail[2], true, end+1
			}
		}
		if meridiem == "" && end < len(ws) {
			switch {
			case ws[end].s == "am" || ws[end].s == "pm":
				meridiem, marked, end = ws[end].s, true, end+1
			case end+1 < len(ws) && (ws[end].s == "a" || ws[end].s == "p") && ws[end+1].s == "m" && gap(end+1) == ".":
				meridiem, marked, end = ws[end].s+"m", true, end+2
			}
		}
		if end < len(ws) && (original(end) == "uur" || original(end) == "o'clock" || original(end) == "o’clock") {
			marked, end = true, end+1
		}
		if !marked && end < len(ws) {
			_, follows := clockFollowers[ws[end].s]
			_, weekday := weekdayWords[ws[end].s]
			if !follows && !weekday {
				continue
			}
		}
		if hour > 23 || minute > 59 || meridiem != "" && (hour < 1 || hour > 12) {
			continue
		}
		year, month, day := scope.Start.Date()
		on := func(h int) time.Time { return time.Date(year, month, day, h, minute, 0, 0, scope.Start.Location()) }
		switch {
		case meridiem != "":
			hour %= 12
			if meridiem == "pm" {
				hour += 12
			}
		case hour == 0 || hour > 12 || strings.HasPrefix(match[1], "0"):
			// Already a 24-hour time.
		default:
			inPart := false
			// A part of the day decides which half of the clock is meant.
			if scope.Start.Hour() != 0 {
				for _, h := range []int{hour, hour + 12, hour + 24} {
					if t := on(h); !t.Before(scope.Start) && t.Before(scope.End) {
						hour, inPart = h, true
						break
					}
				}
			}
			// Otherwise a small bare hour means the afternoon or evening.
			if !inPart && hour < 8 {
				hour += 12
			}
		}
		at := on(hour)
		label := scope.Label
		switch {
		case label == "earlier today":
			label = "today"
		case label != "" && unicode.IsDigit(rune(label[0])):
			label = "on " + label
		}
		used := make([]string, 0, end-i)
		for _, w := range ws[i:end] {
			used = append(used, w.s)
		}
		narrowed := Scope{Start: at.Add(-ClockScopeWindow), End: at.Add(ClockScopeWindow), Label: fmt.Sprintf("around %02d:%02d %s", at.Hour(), at.Minute(), label), Explicit: true}
		return narrowed, calendarConsumedWords(ws, i, end, used, ws), true
	}
	return scope, nil, false
}

// appListGrammar is the wording of "which apps did I use", which is never a
// topic to search for.
var appListGrammar = []string{
	"app", "apps", "application", "applications", "program", "programs", "programma", "programma's", "programmas", "toepassing", "toepassingen",
	"use", "used", "using", "open", "opened", "gebruikt", "geopend", "been",
}

func asksWhichApps(ws []word) bool {
	return len(ws) > 2 && hasWord(ws[:1], "which", "what", "welke") &&
		hasWord(ws[1:2], "apps", "applications", "programs", "programma's", "programmas", "toepassingen") &&
		hasWord(ws, "i", "we", "ik", "wij") && hasWord(ws, "use", "used", "using", "open", "opened", "gebruikt", "geopend")
}
