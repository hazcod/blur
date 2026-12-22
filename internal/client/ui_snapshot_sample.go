package client

import (
	"context"
	"errors"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/profile"
)

// uiSnapshotSample fills the snapshot run's throwaway store with invented
// content. Only openUISnapshotApp sets it, so no other store can be seeded.
type uiSnapshotSample struct {
	seed func(context.Context) error
	// recapSources are the saved sources the staged hourly recap points at.
	recapSources []string
}

// uiSnapshotCapture is one invented window. daysAgo 0 is today.
type uiSnapshotCapture struct {
	daysAgo, hour, minute    int
	app, domain, title, text string
	recap                    bool // behind the staged recap on Today
}

// uiSnapshotCaptures is oldest first, which the activity engine needs. Every person, project and company is
// made up. Only the first message mentions dinner, and it is never from
// yesterday, so that question has a match on another day only.
func uiSnapshotCaptures() []uiSnapshotCapture {
	return []uiSnapshotCapture{
		{daysAgo: 3, hour: 10, minute: 15, app: "com.apple.MobileSMS", title: "Piet Loodgieter",
			text: "Piet Loodgieter\nThe new boiler valve has arrived. I can fit it next week, it takes about an hour and costs 140 euros.\nYou: Great, a morning suits me best.\nPiet Loodgieter: Morning it is. Please keep the cupboard under the stairs clear."},
		{daysAgo: 3, hour: 18, minute: 40, app: "com.apple.MobileSMS", title: "Mum",
			text: "Mum\nAre you free for dinner next week? I am making the leek pie you like.\nYou: Yes please. Shall I bring dessert?\nMum: Bring the lemon tart from Quillon's and your appetite."},
		{daysAgo: 1, hour: 11, app: "com.tinyspeck.slackmacgap", domain: "app.slack.com", title: "#lantern - Fernway Studio - Slack",
			text: "#lantern\nMira Vandersloot: The Lantern pilot with Orchard Bakery moves to the second week of next month.\nTheo Brankel: Then we have time to fix the sync conflicts first.\nMira Vandersloot: Can you send the benchmark notes before the pilot?"},
		{daysAgo: 1, hour: 15, minute: 20, app: "com.apple.Preview", title: "Lantern migration checklist.pdf",
			text: "Lantern migration checklist\n1. Back up the ordering database.\n2. Switch the journal mode to WAL.\n3. Run the sync tests on two tablets.\n4. Confirm the rollback steps with Theo."},
		{daysAgo: 1, hour: 17, minute: 5, app: "com.apple.mail", title: "Allotment plot renewal",
			text: "From: Harbour Street Allotments\nSubject: Allotment plot renewal\nYour plot 14 is due for renewal. Return the signed form by post before the end of the month. The fee stays at 35 euros."},
		{app: "com.apple.Safari", domain: "notes.example", title: "How SQLite write-ahead logging works", recap: true,
			text: "How SQLite write-ahead logging works\nIn WAL mode readers keep working while a single writer appends to the log. Checkpointing folds the log back into the main database file. Lantern style offline apps benefit because reads never wait for a sync."},
		{app: "com.apple.Terminal", title: "lantern-sync: zsh", recap: true,
			text: "lantern-sync % sqlite3 orders.db 'PRAGMA journal_mode'\nwal\nlantern-sync % go test ./sync -run Conflict\nok  example.test/lantern/sync  0.412s"},
		{app: "com.microsoft.VSCode", title: "conflict.go: lantern-sync",
			text: "conflict.go\npackage sync\n// Resolve keeps the newest order line when two tablets edited the same Lantern order.\nfunc Resolve(a, b Line) Line {\n\tif b.EditedAt.After(a.EditedAt) {\n\t\treturn b\n\t}\n\treturn a\n}"},
		{app: "com.tinyspeck.slackmacgap", domain: "app.slack.com", title: "#lantern - Fernway Studio - Slack",
			text: "#lantern\nTheo Brankel: Conflict tests pass on both tablets.\nMira Vandersloot: Good. I will tell Orchard Bakery that Lantern is on schedule."},
		{app: "com.apple.MobileSMS", title: "Sam",
			text: "Sam\nA parcel for you landed at my place.\nYou: Thanks, I will pick it up after work.\nSam: The kettle is on whenever you get here."},
		{app: "com.apple.mail", title: "Quote for the second tablet stand",
			text: "From: Noor at Orchard Bakery\nSubject: Quote for the second tablet stand\nThe quote for the second stand looks fine. Please go ahead and include it with the Lantern pilot invoice."},
		{app: "com.apple.Safari", domain: "trains.example", title: "Departures from Veldhaven Central",
			text: "Departures from Veldhaven Central\n17:42 to Oosterwijk, platform 3, on time.\n18:12 to Oosterwijk, platform 3, on time."},
	}
}

var uiSnapshotNotes = []string{
	"Lantern: decide on WAL before the pilot with Orchard Bakery.",
	"Gift idea for Mum: a seed tin and new gardening gloves.",
}

var uiSnapshotTasks = []string{
	"Send the Lantern benchmark notes to Mira",
	"Book the boiler visit with Piet",
	"Post the signed allotment form",
}

var uiSnapshotLibrary = []struct {
	kind       knowledge.Kind
	name, note string
}{
	{knowledge.Person, "Mira Vandersloot", "Works on Project Lantern and looks after the sync service."},
	{knowledge.Project, "Project Lantern", "Offline sync for the ordering tablets at Orchard Bakery."},
	{knowledge.Topic, "SQLite write-ahead logging", "Background for the Lantern storage decision."},
}

var uiSnapshotProfile = []struct {
	kind profile.Kind
	text string
}{
	{profile.Fact, "I prefer meetings after 10 in the morning."},
	{profile.WritingRule, "Keep emails short and start with the decision."},
}

// uiSnapshotVisit is when a capture was on screen.
type uiSnapshotVisit struct {
	from, to time.Time
}

// uiSnapshotVisits dates the captures relative to now. Earlier days keep their
// clock times. Today's are spread over the last five hours, but never before
// midnight, so today's time report is filled whenever the run happens.
func uiSnapshotVisits(captures []uiSnapshotCapture, now time.Time) []uiSnapshotVisit {
	year, month, day := now.Date()
	start := time.Date(year, month, day, 0, 0, 0, 0, now.Location())
	if earliest := now.Add(-5 * time.Hour); earliest.After(start) {
		start = earliest
	}
	today := 0
	for _, c := range captures {
		if c.daysAgo == 0 {
			today++
		}
	}
	block := now.Sub(start) / time.Duration(max(1, today))
	visits := make([]uiSnapshotVisit, len(captures))
	next := start
	for i, c := range captures {
		if c.daysAgo == 0 {
			visits[i] = uiSnapshotVisit{next, next.Add(min(block, 40*time.Minute))}
			next = next.Add(block)
			continue
		}
		from := time.Date(year, month, day-c.daysAgo, c.hour, c.minute, 0, 0, now.Location())
		visits[i] = uiSnapshotVisit{from, from.Add(12 * time.Minute)}
	}
	return visits
}

// seedUISnapshotSample turns the answer model off and then writes the invented
// content through the calls the app itself uses.
func (a *LocalApp) seedUISnapshotSample(ctx context.Context, now time.Time) error {
	c := a.Client
	// The same change the AI settings switch saves when it is turned off.
	settings := c.LocalAISettings()
	settings.Enabled, settings.BackgroundSummaries, settings.AutomaticLibrary = false, false, false
	settings.RemoteAskEnabled, settings.RemoteNotesEnabled = false, false
	if err := c.ConfigureLocalAI(ctx, settings); err != nil {
		return err
	}
	if c.LocalAIEnabled() || c.AskUsesModel() {
		return errors.New("ui snapshot: the answer model is still on")
	}

	engine := activity.New(activity.Config{})
	captures := uiSnapshotCaptures()
	visits := uiSnapshotVisits(captures, now)
	epoch := visits[0].from
	var recap []string
	record := func(event activity.Event, at time.Time) error {
		event.Monotonic, event.Wall = int64(at.Sub(epoch)), at.UTC()
		segments, err := engine.Apply(event)
		if err != nil {
			return err
		}
		for _, segment := range segments {
			if err := a.store.PutActivitySegment(ctx, segment); err != nil {
				return err
			}
		}
		return nil
	}
	for i, item := range captures {
		observation, err := capture.SanitizeObservation(item.app, item.domain, item.text, capture.MaxObservationTextBytes)
		if err != nil {
			return err
		}
		observation = observation.WithTitle(item.title)
		visit := visits[i]
		if err := a.store.PutObservationAt(ctx, observation, visit.from.UTC()); err != nil {
			return err
		}
		if err := a.store.RecordObservationSighting(ctx, observation, visit.to.UTC()); err != nil {
			return err
		}
		// The same notification live capture sends, which wakes the index.
		a.notifyCapturedObservation(observation, visit.to)
		seen := activity.Event{Kind: activity.Seen, SourceID: observation.ContentID(), AppID: item.app, Domain: item.domain}
		for at := visit.from; at.Before(visit.to); at = at.Add(time.Minute) {
			if err := record(seen, at); err != nil {
				return err
			}
		}
		if err := record(activity.Event{Kind: activity.Idle}, visit.to); err != nil {
			return err
		}
		if item.recap {
			recap = append(recap, observation.ContentID())
		}
	}

	for _, text := range uiSnapshotNotes {
		if _, err := c.AddNote(text); err != nil {
			return err
		}
	}
	// No reminders: nothing may be scheduled with macOS.
	for _, title := range uiSnapshotTasks {
		if _, err := c.CreateTask(ctx, title, nil); err != nil {
			return err
		}
	}
	for _, entry := range uiSnapshotLibrary {
		if _, err := c.AddKnowledge(ctx, entry.kind, entry.name, entry.note); err != nil {
			return err
		}
	}
	for _, entry := range uiSnapshotProfile {
		if _, err := c.CreateProfile(ctx, entry.kind, entry.text, profile.Scope{}); err != nil {
			return err
		}
	}
	a.exactIndex.Wake()
	for {
		pending, err := c.ExactIndexPending(ctx)
		if err != nil {
			return err
		}
		if !pending {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(uiSnapshotPoll):
		}
	}
	c.uiSample.recapSources = recap
	return nil
}
