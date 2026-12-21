package assistant

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPlanDropsGenericWords(t *testing.T) {
	for question, want := range map[string][]string{
		"what does chloe need from me":            {"chloe"},
		"when will my parcel arrive":              {"arrive", "parcel"},
		"did mama message me":                     {"mama"},
		"what did samira want me to change":       {"change", "samira"},
		"what did I discuss with Will about rent": {"discuss", "rent", "will"},
		"wanneer is de afspraak bij de tandarts":  {"afspraak", "tandarts"},
	} {
		plan, err := PlanQuestion(question, time.Date(2026, 11, 16, 15, 30, 0, 0, time.UTC), nil)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Kind == KindGeneral {
			var ok bool
			if plan, ok = memoryLookupCandidate(plan, nil); !ok {
				t.Fatalf("%q is not a memory candidate", question)
			}
		}
		if !slices.Equal(plan.Terms, want) {
			t.Errorf("%q terms = %v, want %v", question, plan.Terms, want)
		}
	}
}

func TestPlanNewestAndUpcomingEventDay(t *testing.T) {
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, time.UTC)
	for question, want := range map[string]struct{ newest, scoped bool }{
		"what was the last thing samira asked me": {newest: true},
		"show me the most recent invoice I saw":   {newest: true},
		"what did I do last week":                 {scoped: true},
		"who picks up finn on wednesday":          {},
		"who messaged me on wednesday":            {scoped: true},
	} {
		plan, err := PlanQuestion(question, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Newest != want.newest || !plan.Scope.IsZero() != want.scoped {
			t.Errorf("%q newest=%t scope=%+v", question, plan.Newest, plan.Scope)
		}
	}
}

func TestPossessiveDetailGuard(t *testing.T) {
	evidence := []Evidence{{Text: "Youssef Bey\nSecurity consultant"}}
	for question, want := range map[string]bool{
		"what's youssef's background":            false,
		"when is my doctor's appointment":        false,
		"what is Youssef's deployment deadline?": true,
	} {
		if got := namedAttributeIsUnsupported(question, evidence); got != want {
			t.Errorf("namedAttributeIsUnsupported(%q) = %t, want %t", question, got, want)
		}
	}
}

func TestTopicWordRejectsWordsThatSayNothingAboutAQuestion(t *testing.T) {
	for _, word := range []string{"can", "will", "new", "wed", "nov", "the", "what", "need", "friday", "wat", "een"} {
		if TopicWord(word) {
			t.Errorf("TopicWord(%q) = true, want false", word)
		}
	}
	for _, word := range []string{"invoice", "pick", "pdf", "tandarts", "retest", "mark"} {
		if !TopicWord(word) {
			t.Errorf("TopicWord(%q) = false, want true", word)
		}
	}
}

func TestAppNameAfterAnArticleScopesTheQuestion(t *testing.T) {
	now := time.Date(2026, 11, 16, 15, 30, 0, 0, time.UTC)
	apps := []KnownApp{{ID: "com.apple.Terminal", Name: "Terminal"}}
	for _, question := range []string{"what did I do in the terminal yesterday", "what did I do in terminal yesterday", "wat heb ik gisteren in de terminal gedaan"} {
		plan, err := PlanQuestion(question, now, apps)
		if err != nil || len(plan.AppIDs) != 1 || !strings.EqualFold(plan.AppIDs[0], "com.apple.Terminal") {
			t.Errorf("PlanQuestion(%q) apps = %v, %v, want Terminal", question, plan.AppIDs, err)
		}
	}
	// Without a locative the word is a topic, not the app.
	plan, err := PlanQuestion("what is the terminal velocity of a falling cat", now, apps)
	if err != nil || len(plan.AppIDs) != 0 {
		t.Errorf("topic word scoped to the app: %v, %v", plan.AppIDs, err)
	}
}
