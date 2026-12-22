package reminders

import (
	"regexp"
	"strings"
	"time"
)

// Dutch reminders are read into the same English schedule words that Parse and
// Continue already understand, so dates, defaults, repeats and follow-up
// replies behave alike in both languages.
var dutchRequest = regexp.MustCompile(`(?i)^herinner\s+(?:me|mij)(?:\s+(?:eraan|er\s+aan))?(?:\s+|[.!]*$)`)

var dutchWeekdays = map[string]string{"maandag": "monday", "dinsdag": "tuesday", "woensdag": "wednesday", "donderdag": "thursday", "vrijdag": "friday", "zaterdag": "saturday", "zondag": "sunday"}
var dutchMonths = map[string]string{"januari": "january", "februari": "february", "maart": "march", "april": "april", "mei": "may", "juni": "june", "juli": "july", "augustus": "august", "september": "september", "oktober": "october", "november": "november", "december": "december"}
var dutchDays = map[string]string{
	"vandaag": "today", "morgen": "tomorrow", "overmorgen": "day after tomorrow", "vanavond": "tonight",
	"vanochtend": "this morning", "vanmorgen": "this morning", "vanmiddag": "this afternoon",
	"morgenochtend": "tomorrow morning", "morgenmiddag": "tomorrow afternoon", "morgenavond": "tomorrow evening",
	"dagelijks": "daily", "elke dag": "every day", "iedere dag": "every day",
}

var dutchSpokenDelays = map[string]string{
	"een half uur": "in 30 minutes", "een half uurtje": "in 30 minutes", "anderhalf uur": "in 90 minutes",
	"een kwartier": "in 15 minutes", "een kwartiertje": "in 15 minutes",
}

const dutchWeekday = `(?:maandag|dinsdag|woensdag|donderdag|vrijdag|zaterdag|zondag)`
const dutchMonth = `(?:januari|februari|maart|april|mei|juni|juli|augustus|september|oktober|november|december)`

type dutchPhrase struct {
	pattern string
	kind    int
}

const (
	dutchDate = iota
	dutchClock
	dutchDelay
	// dutchUnclear is timing that Blur recognizes but cannot resolve. It must
	// lead to a question, never to a guessed time or a date inside the title.
	dutchUnclear
)

var dutchPhrases = []dutchPhrase{
	{`om\s+(?:half|kwart)(?:\s+(?:voor|over))?(?:\s+[\pL\pN]+)?`, dutchUnclear},
	{`(?:volgende|komende)\s+(?:week|maand)|(?:dit|volgend|komend)\s+weekend|straks|later`, dutchUnclear},
	{`om\s+[0-9]{1,2}(?:[:.][0-9]{2})?(?:\s*(?:uur|u))?(?:\s+['’]s\s+(?:ochtends|morgens|middags|avonds))?`, dutchClock},
	{`over\s+(?:een\s+half\s+uur(?:tje)?|een\s+kwartier(?:tje)?|anderhalf\s+uur|(?:[0-9]{1,6}|een)\s+(?:seconden?|minuten|minuut|uur|dagen|dag|weken|week))`, dutchDelay}, //nolint:misspell // "tje" is the Dutch diminutive ending, not a misspelling.
	{`(?:op\s+)?[0-9]{1,2}\s+` + dutchMonth + `(?:\s+[0-9]{4})?`, dutchDate},
	{`(?:(?:op|elke|iedere|volgende|aanstaande)\s+)?` + dutchWeekday, dutchDate},
	{`elke\s+dag|iedere\s+dag|dagelijks|vandaag|overmorgen|morgenochtend|morgenmiddag|morgenavond|vanmorgen|vanochtend|vanmiddag|vanavond|morgen`, dutchDate},
}

var dutchTiming = compileDutchTiming()

func compileDutchTiming() *regexp.Regexp {
	patterns := make([]string, len(dutchPhrases))
	for i, phrase := range dutchPhrases {
		patterns[i] = phrase.pattern
	}
	return regexp.MustCompile(`(?i)(?:^|\s)(?:` + strings.Join(patterns, "|") + `)(?:$|[\s,.!])`)
}

// DutchTimed reports whether a Dutch timing phrase occurs anywhere in the
// text, so that a caller does not save a timed request as an undated one.
func DutchTimed(text string) bool { return dutchTiming.MatchString(text) }

var dutchLeading, dutchTrailing = compileDutchPhrases()

func compileDutchPhrases() (leading, trailing []*regexp.Regexp) {
	for _, phrase := range dutchPhrases {
		leading = append(leading, regexp.MustCompile(`(?i)^(?:`+phrase.pattern+`)(?:\s+|$)`))
		trailing = append(trailing, regexp.MustCompile(`(?i)(?:^|\s+)(?:`+phrase.pattern+`)$`))
	}
	return leading, trailing
}

type dutchSchedule struct {
	date, clock, delay string
	unclear            bool
}

func (s *dutchSchedule) add(kind int, phrase string) {
	words := strings.Fields(strings.ToLower(phrase))
	switch kind {
	case dutchUnclear:
		s.unclear = true
	case dutchDelay:
		if delay, ok := dutchSpokenDelays[strings.Join(words[1:], " ")]; ok {
			s.delay = delay
			return
		}
		number := words[1]
		if number == "een" {
			number = "1"
		}
		unit := map[string]string{"seconde": "seconds", "seconden": "seconds", "minuut": "minutes", "minuten": "minutes", "uur": "hours", "dag": "days", "dagen": "days", "week": "weeks", "weken": "weeks"}[words[2]]
		s.delay = "in " + number + " " + unit
	case dutchClock:
		clock := strings.TrimRight(strings.ReplaceAll(words[1], ".", ":"), "u")
		switch words[len(words)-1] {
		case "ochtends", "morgens":
			clock += " am"
		case "middags", "avonds":
			clock += " pm"
		}
		s.clock = clock
	case dutchDate:
		s.date = dutchDateWords(words)
	}
}

func dutchDateWords(words []string) string {
	if day, ok := dutchDays[strings.Join(words, " ")]; ok {
		return day
	}
	last := words[len(words)-1]
	if day, ok := dutchWeekdays[last]; ok {
		switch words[0] {
		case "elke", "iedere":
			return "every " + day
		case "volgende":
			return "next " + day
		}
		return day
	}
	if words[0] == "op" {
		words = words[1:]
	}
	words[1] = dutchMonths[words[1]]
	return "on " + strings.Join(words, " ")
}

// spec joins the parts into one schedule. Two kinds of timing at once, such as
// a delay and a date, are unclear.
func (s dutchSchedule) spec() (string, bool) {
	if s.delay != "" {
		return s.delay, !s.unclear && s.date == "" && s.clock == ""
	}
	spec := s.date
	if s.clock != "" {
		spec = strings.TrimSpace(spec + " at " + s.clock)
	}
	return spec, !s.unclear
}

// take removes timing phrases from one end of the text.
func (s *dutchSchedule) take(text string, patterns []*regexp.Regexp) string {
	for found := true; found; {
		found = false
		for i, pattern := range patterns {
			at := pattern.FindStringIndex(text)
			if at == nil {
				continue
			}
			s.add(dutchPhrases[i].kind, strings.TrimSpace(text[at[0]:at[1]]))
			text = strings.TrimSpace(text[:at[0]] + text[at[1]:])
			found = true
			break
		}
	}
	return text
}

// DutchRequest returns what follows "herinner me" or "herinner mij".
func DutchRequest(input string) (string, bool) {
	input = strings.TrimSpace(input)
	at := dutchRequest.FindStringIndex(input)
	if at == nil {
		return "", false
	}
	return strings.TrimSpace(input[at[1]:]), true
}

var dutchPolite = regexp.MustCompile(`(?i),?\s+(?:alsjeblieft|aub|a\.u\.b)$`)
var dutchConnector = regexp.MustCompile(`(?i)^(?:(?:eraan|er\s+aan)(?:\s+|$))?(?:(?:aan(?:\s+(?:de|het|een))?|om|dat\s+ik|dat)(?:\s+|$))?`)

func parseDutch(rest string, now time.Time, zoneName string) (Draft, error) {
	var when dutchSchedule
	text := dutchPolite.ReplaceAllString(strings.TrimRight(rest, ".! "), "")
	text = when.take(text, dutchLeading)
	connector := dutchConnector.FindString(text)
	title := when.take(text[len(connector):], dutchTrailing)
	// "De was" is the laundry; without its article the title reads as a verb.
	if strings.EqualFold(title, "was") && strings.HasSuffix(strings.ToLower(connector), "de ") {
		title = "de " + title
	}
	spec, clear := when.spec()
	if clear {
		return schedule(title, NormalizeSchedule(spec), now, zoneName)
	}
	// Keep a readable date so that the reply only has to supply the time.
	draft, err := schedule(title, "", now, zoneName)
	draft.When = when.date
	return draft, err
}

// dutchReply translates a follow-up that consists of Dutch timing only.
func dutchReply(reply string) (string, bool) {
	var when dutchSchedule
	if when.take(strings.TrimRight(reply, ".! "), dutchLeading) != "" {
		return "", false
	}
	spec, clear := when.spec()
	return spec, clear && spec != ""
}
