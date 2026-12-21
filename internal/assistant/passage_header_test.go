package assistant

import (
	"strings"
	"testing"
	"time"
)

func TestPassageHeader(t *testing.T) {
	zone := time.FixedZone("test", 3600)
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, zone)
	at := func(year, month, day, hour, minute int) time.Time {
		return time.Date(year, time.Month(month), day, hour, minute, 0, 0, zone).UTC()
	}
	chat := Evidence{AppID: "net.whatsapp.WhatsApp", AppName: "WhatsApp", Title: "Mama - WhatsApp", CapturedAt: at(2026, 11, 11, 19, 5)}
	with := func(change func(*Evidence)) Evidence {
		item := chat
		change(&item)
		return item
	}
	tests := []struct {
		name string
		item Evidence
		want string
	}{
		{"app, window and day", chat, "WhatsApp · Mama · Wed 11 Nov, 19:05"},
		{"today", with(func(e *Evidence) { e.CapturedAt = at(2026, 11, 16, 15, 5) }), "WhatsApp · Mama · today 15:05"},
		{"yesterday", with(func(e *Evidence) { e.CapturedAt = at(2026, 11, 15, 14, 47) }), "WhatsApp · Mama · yesterday 14:47"},
		{"another year", with(func(e *Evidence) { e.CapturedAt = at(2025, 11, 11, 19, 5) }), "WhatsApp · Mama · Tue 11 Nov 2025, 19:05"},
		{"unknown time", with(func(e *Evidence) { e.TimeUnknown = true }), "WhatsApp · Mama"},
		{"no title", with(func(e *Evidence) { e.Title = ""; e.TimeUnknown = true }), "WhatsApp"},
		{"title is the app", with(func(e *Evidence) { e.Title = "whatsapp"; e.TimeUnknown = true }), "WhatsApp"},
		{"app name from the id", with(func(e *Evidence) { e.AppName = ""; e.TimeUnknown = true }), "WhatsApp · Mama"},
		{"dash suffix", with(func(e *Evidence) {
			e.AppName, e.Title, e.TimeUnknown = "Slack", "Dima Vermeulen (DM) - Cresco — Slack", true
		}), "Slack · Dima Vermeulen (DM) - Cresco"},
		{"vendor suffix", with(func(e *Evidence) {
			e.AppName, e.Title, e.TimeUnknown = "Teams2", "Planning | Microsoft Teams", true
		}), "Teams2 · Planning"},
		{"multi-line title", with(func(e *Evidence) { e.Title, e.TimeUnknown = "a\n  b", true }), "WhatsApp · a b"},
		{"long title", with(func(e *Evidence) { e.Title, e.TimeUnknown = strings.Repeat("é", 100), true }), "WhatsApp · " + strings.Repeat("é", 80) + "…"},
		{"recap", with(func(e *Evidence) { e.Layer = LayerHour }), ""},
		{"task", with(func(e *Evidence) { e.Origin, e.AppID = OriginTask, "blur.tasks" }), ""},
		{"note", with(func(e *Evidence) { e.AppID, e.AppName = "sh.blur.notes", "Blur notes" }), "Note · Wed 11 Nov, 19:05"},
		{"voice", with(func(e *Evidence) { e.AppID, e.AppName = "sh.blur.meetings", "Voice transcript (1)" }), "Voice note · Wed 11 Nov, 19:05"},
		{"voice without a time", with(func(e *Evidence) { e.AppID, e.TimeUnknown = "sh.blur.meetings", true }), "Voice note"},
		{"other own source", with(func(e *Evidence) { e.AppID = "sh.blur.library" }), ""},
		{"no app", Evidence{CapturedAt: chat.CapturedAt}, ""},
	}
	for _, test := range tests {
		if got := passageHeader(test.item, now); got != test.want {
			t.Errorf("%s: header = %q, want %q", test.name, got, test.want)
		}
	}
}

func TestQuotedAnswerLabelsCapturesWithoutChangingTheModelPayload(t *testing.T) {
	item := Evidence{SourceID: strings.Repeat("a", 64), AppID: "com.apple.mail", AppName: "Mail", Text: "The launch is Monday."}
	bare, err := PackContext("when is the launch", []Evidence{item})
	if err != nil {
		t.Fatal(err)
	}
	item.Title = "Launch plan"
	titled, err := PackContext("when is the launch", []Evidence{item})
	if err != nil || titled.User != bare.User || titled.System != bare.System {
		t.Fatalf("window title reached the model payload: %q %v", titled.User, err)
	}
	item.TimeUnknown = true
	got, err := quotedEvidenceAnswer("when is the launch", Plan{Kind: KindLookup}, []Evidence{item}, Diagnosis{}, ContextTokenLimit)
	if err != nil || got.Answer.Text != "Saved passages:\n\n[1] Mail · Launch plan\n“The launch is Monday.”" {
		t.Fatalf("answer = %q %v", got.Answer.Text, err)
	}
}
