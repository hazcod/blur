package assistant

import (
	"strings"
	"testing"
	"time"
)

type scopeCase struct {
	q          string
	kind       Kind
	label      string
	start, end time.Time
}

func checkScopes(t *testing.T, now time.Time, tests []scopeCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(now.Format("Mon")+" "+tt.q, func(t *testing.T) {
			plan, err := PlanQuestion(tt.q, now, nil)
			if err != nil {
				t.Fatal(err)
			}
			s := plan.Scope
			if plan.Kind != tt.kind || s.Label != tt.label || !s.Explicit || !s.Start.Equal(tt.start) || !s.End.Equal(tt.end) {
				t.Fatalf("plan = %+v, want %v %s [%v, %v)", plan, tt.kind, tt.label, tt.start, tt.end)
			}
			if len(plan.Terms) != 0 {
				t.Fatalf("time words leaked into topic terms: %q", strings.Join(plan.Terms, " "))
			}
		})
	}
}

func TestWeekendScopes(t *testing.T) {
	loc := brussels(t)
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, loc) }
	monday := time.Date(2026, 11, 16, 15, 30, 0, 0, loc)
	var weekday []scopeCase
	for _, q := range []string{
		"summarize my weekend", "what did I do this weekend", "what did I do last weekend", "what did I do over the weekend",
		"what did I do on the weekend", "recap the weekend", "wat heb ik dit weekend gedaan", "wat heb ik afgelopen weekend gedaan",
		"wat heb ik vorig weekend gedaan", "wat heb ik in het weekend gedaan",
	} {
		weekday = append(weekday, scopeCase{q, KindRecap, "last weekend", day(14, 0), day(16, 0)})
	}
	checkScopes(t, monday, weekday)
	checkScopes(t, day(20, 9), []scopeCase{{"summarize my weekend", KindRecap, "last weekend", day(14, 0), day(16, 0)}})
	for _, now := range []time.Time{day(21, 11), day(22, 11)} {
		checkScopes(t, now, []scopeCase{
			{"summarize my weekend", KindRecap, "this weekend", day(21, 0), now},
			{"what did I do this weekend", KindRecap, "this weekend", day(21, 0), now},
			{"wat heb ik dit weekend gedaan", KindRecap, "this weekend", day(21, 0), now},
			{"what did I do over the weekend", KindRecap, "this weekend", day(21, 0), now},
			{"what did I do last weekend", KindRecap, "last weekend", day(14, 0), day(16, 0)},
			{"wat heb ik afgelopen weekend gedaan", KindRecap, "last weekend", day(14, 0), day(16, 0)},
		})
	}
}

func TestWeekendWordsThatDoNotNameAPastRange(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, brussels(t)) // Wednesday
	for _, q := range []string{
		"what is a good weekend recipe", "what did I read about the weekend rates", "what are my plans for this weekend",
		"what do I have this weekend", "what are we doing next weekend", "find my weekend trip booking",
	} {
		plan, err := PlanQuestion(q, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.Scope.IsZero() {
			t.Errorf("%q was scoped to %+v", q, plan.Scope)
		}
	}
}

func TestClockTimesNarrowADay(t *testing.T) {
	loc := brussels(t)
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, loc) // Monday
	at := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, loc) }
	around := func(q, label string, d, h, m int) scopeCase {
		return scopeCase{q, KindRecap, label, at(d, h-1, m), at(d, h+1, m)}
	}
	checkScopes(t, now, []scopeCase{
		around("what was I doing around 2pm yesterday", "around 14:00 yesterday", 15, 14, 0),
		around("what was I doing around 2 p.m. yesterday", "around 14:00 yesterday", 15, 14, 0),
		around("what was I doing at 14:00 yesterday", "around 14:00 yesterday", 15, 14, 0),
		around("what was I doing yesterday around 2", "around 14:00 yesterday", 15, 14, 0),
		around("what was I doing yesterday at about 2:30", "around 14:30 yesterday", 15, 14, 30),
		around("what did I do yesterday at 2am", "around 02:00 yesterday", 15, 2, 0),
		around("what did I do yesterday at 02:00", "around 02:00 yesterday", 15, 2, 0),
		around("what was I doing this morning around 10", "around 10:00 this morning", 16, 10, 0),
		around("what did I do this morning at 7", "around 07:00 this morning", 16, 7, 0),
		around("what did I do yesterday evening around 7", "around 19:00 yesterday evening", 15, 19, 0),
		around("what did I do today at 12", "around 12:00 today", 16, 12, 0),
		around("what did I do on friday around 9", "around 09:00 on Friday", 13, 9, 0),
		around("what did I do on 8 November at 3pm", "around 15:00 on 8 November 2026", 8, 15, 0),
		around("wat heb ik gisteren rond 14 uur gedaan", "around 14:00 yesterday", 15, 14, 0),
		around("wat heb ik rond 2 uur gisteren gedaan", "around 14:00 yesterday", 15, 14, 0),
		around("wat heb ik gisteren omstreeks 14u30 gedaan", "around 14:30 yesterday", 15, 14, 30),
		around("wat heb ik gisteren om 9 uur gedaan", "around 09:00 yesterday", 15, 9, 0),
	})
}

// Numbers that count something, rather than tell the time, keep the whole day.
func TestNumbersThatAreNotClockTimesKeepTheDay(t *testing.T) {
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, brussels(t))
	for _, q := range []string{
		"what did I do yesterday for about 2 hours", "what did I read yesterday about 3 invoices",
		"what did I do yesterday at 2 clients", "what did I say yesterday about 10 servers",
	} {
		plan, err := PlanQuestion(q, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Scope.Label != "yesterday" || plan.Scope.End.Sub(plan.Scope.Start) != 24*time.Hour {
			t.Errorf("%q scope = %+v, want all of yesterday", q, plan.Scope)
		}
	}
}

func TestWhichAppsQuestions(t *testing.T) {
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, brussels(t))
	for q, label := range map[string]string{
		"which apps did I use today": "today", "what apps did I use yesterday": "yesterday",
		"what apps have I used this week": "this week", "which applications did I open this morning": "this morning",
		"welke apps heb ik vandaag gebruikt": "today", "welke programma's heb ik gisteren gebruikt": "yesterday",
		"which apps did I use": "",
	} {
		plan, err := PlanQuestion(q, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Kind != KindTime || !plan.AppList || len(plan.Terms) != 0 || plan.Scope.Label != label {
			t.Errorf("%q plan = %+v, want an app list for %q", q, plan, label)
		}
	}
	for _, q := range []string{"which apps did I use for the Orfit retest", "what apps should I use for notes", "which app did Samira mention"} {
		plan, err := PlanQuestion(q, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if plan.AppList {
			t.Errorf("%q was read as an app list: %+v", q, plan)
		}
	}
}
