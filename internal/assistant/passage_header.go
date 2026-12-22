package assistant

import (
	"strings"
	"time"

	"github.com/hazcod/blur/internal/appidentity"
)

// headerTitleRunes keeps a long window title from burying its passage.
const headerTitleRunes = 80

// passageHeader says where and when a quoted passage was seen, for the person
// reading the answer: the app and window of a screen capture, or that it is a
// note or a voice note of their own. Summaries and tasks get no header here; see TaskPassage. now
// carries the person's time zone.
func passageHeader(item Evidence, now time.Time) string {
	if item.Layer != LayerSource || item.Origin != "" && item.Origin != OriginRelatedProject {
		return ""
	}
	var header string
	switch {
	case item.AppID == "sh.blur.notes":
		header = "Note"
	case item.AppID == "sh.blur.meetings":
		header = "Voice note"
	case strings.HasPrefix(item.AppID, "blur."), strings.HasPrefix(item.AppID, "sh.blur."):
		return ""
	default:
		app := item.AppName
		if app == "" {
			if item.AppID == "" {
				return ""
			}
			app = appidentity.AppDisplayName(item.AppID)
		}
		header = app
		if title := windowLabel(item.Title, app); title != "" {
			header += ", " + title
		}
	}
	if item.TimeUnknown || item.CapturedAt.IsZero() {
		return header
	}
	return header + ", " + passageTime(item.CapturedAt, now)
}

// passageTime says when something was saved, in the person's time zone.
func passageTime(value, now time.Time) string {
	at := value.In(now.Location())
	day := func(t time.Time) string { return t.Format(time.DateOnly) }
	switch {
	case day(at) == day(now):
		return "today " + at.Format("15:04")
	case day(at) == day(now.AddDate(0, 0, -1)):
		return "yesterday " + at.Format("15:04")
	case at.Year() == now.Year():
		return at.Format("Mon 2 Jan, 15:04")
	}
	return at.Format("Mon 2 Jan 2006, 15:04")
}

// WindowLabel is a window title as it reads next to its app's name: without
// the app name many windows append, and cut when it is very long. It is ""
// when the title says nothing beyond the app.
func WindowLabel(title, app string) string { return windowLabel(title, app) }

// windowLabel drops the app name that many windows append to their title, so
// the header does not say it twice.
func windowLabel(title, app string) string {
	title = strings.Join(strings.Fields(title), " ")
	// Some bundle names carry a version digit the window title does not.
	name := strings.ToLower(strings.TrimRight(app, "0123456789"))
	cut, width := -1, 0
	for _, separator := range []string{" - ", " — ", " – ", " | "} {
		if at := strings.LastIndex(title, separator); at > cut {
			cut, width = at, len(separator)
		}
	}
	if cut >= 0 {
		suffix := strings.ToLower(title[cut+width:])
		if suffix == name || strings.HasSuffix(suffix, " "+name) {
			title = title[:cut]
		}
	}
	if strings.EqualFold(title, app) {
		return ""
	}
	if runes := []rune(title); len(runes) > headerTitleRunes {
		return string(runes[:headerTitleRunes]) + "…"
	}
	return title
}
