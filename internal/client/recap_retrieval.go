package client

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hazcod/blur/internal/activity"
	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/storage"
)

const maxRecapChroniclePages = 32 // the supported 31-day range holds at most 744 UTC hours

// Recaps sample the requested period rather than the latest few captures.
// Full originals stay available to the source inspector; model packing has its
// own much smaller budget. At most eight raw 1 MiB records are retained.
//
// recapEvidenceWithDiagnosis also reports how many in-scope day or week
// rollups are waiting to be regenerated.
func (c *Client) recapEvidenceWithDiagnosis(ctx context.Context, plan assistant.Plan, start, end time.Time, segments []activity.Segment, diagnosis *assistant.Diagnosis) ([]assistant.Evidence, bool, error) {
	if end.Sub(start) > storage.MaxObservationWindow {
		return c.longRecapEvidence(ctx, plan, start, end, diagnosis)
	}
	return c.recapEvidenceWindow(ctx, plan, start, end, segments, diagnosis, assistant.MaxEvidenceSources)
}

func (c *Client) recapEvidenceWindow(ctx context.Context, plan assistant.Plan, start, end time.Time, segments []activity.Segment, diagnosis *assistant.Diagnosis, rawLimit int) ([]assistant.Evidence, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if !end.After(start) || end.Sub(start) > storage.MaxObservationWindow {
		return nil, false, ErrActivityLimit
	}
	if now := c.askClock(); now.Before(end) {
		end = now.Add(time.Nanosecond)
	}
	if !end.After(start) {
		return nil, false, nil
	}
	segments = recapSegmentsInWindow(segments, start, end)
	// Whole local days and ISO weeks come from stored rollups; hour recaps and
	// raw captures only fill the partial periods around them.
	rollups, covered, dirty, err := c.recapRollups(ctx, plan, start, end)
	if err != nil {
		return nil, false, err
	}
	if diagnosis != nil {
		diagnosis.RollupsDirty = dirty
	}
	var candidates []assistant.Evidence
	if c.chronicles != nil && len(plan.AppIDs)+len(plan.Domains) == 0 {
		after := ""
		seen := map[string]bool{}
		for page := 0; ; page++ {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			rows, next, err := c.chronicles.ListChronicles(ctx, start.UTC(), end.UTC(), after, planRecapChronicle)
			if err != nil {
				return nil, false, err
			}
			if len(rows) > planRecapChronicle {
				return nil, false, ErrInvalidRequest
			}
			for _, row := range rows {
				// A summary crossing a requested boundary also contains work
				// outside that scope. Primary captures fill that boundary.
				if strings.TrimSpace(row.Text) == "" || row.Start.Before(start) || row.End.After(end) || !row.End.After(row.Start) || coveredByRollup(covered, row.Start, row.End) {
					continue
				}
				// A recap is its own derived source. Reusing its first supporting
				// capture ID makes separate hour summaries collapse during
				// time-distributed selection and falsely labels the recap as that
				// raw capture. Bind the citation to this exact recap instead.
				id := syntheticID("chronicle", row.HourID, row.Start.UTC().Format(time.RFC3339Nano), row.End.UTC().Format(time.RFC3339Nano), row.Text)
				candidates = append(candidates, assistant.Evidence{SourceID: id, Text: row.Text, Layer: assistant.LayerHour, CapturedAt: row.Start, EndAt: row.End, SourceIDs: append([]string(nil), row.SourceIDs...), CoverageLimited: hourRecapCoverageLimited(row)})
			}
			if next == "" {
				break
			}
			if len(rows) == 0 || next == after || seen[next] || page+1 >= maxRecapChroniclePages {
				return nil, false, ErrActivityLimit
			}
			seen[next], after = true, next
		}
	}

	var raw []assistant.Evidence
	sampled := false
	for _, row := range rollups {
		sampled = sampled || row.CoverageLimited
	}
	seenRaw := map[string]bool{}
	for bin := 0; bin < rawLimit; bin++ {
		from := start.Add(end.Sub(start) * time.Duration(bin) / time.Duration(rawLimit))
		to := start.Add(end.Sub(start) * time.Duration(bin+1) / time.Duration(rawLimit))
		if !to.After(from) {
			continue
		}
		items, more, err := c.recentPlanEvidenceWithCoverage(ctx, plan, from, to, recapSegmentsInWindow(segments, from, to), 1)
		if err != nil {
			return nil, false, err
		}
		sampled = sampled || more
		for _, item := range items {
			if !seenRaw[item.SourceID] {
				raw = append(raw, item)
				seenRaw[item.SourceID] = true
			}
		}
	}
	zone, zoneErr := loadZone(localZoneName())
	if zoneErr != nil {
		zone = time.UTC
	}
	// Over several days the spare slots are shared between the days first.
	// Filling them from the newest captures alone lets the last day crowd out
	// the others.
	if days := recapLocalDays(start, end, zone, rawLimit); len(raw) < rawLimit && len(days) > 1 {
		perDay := rawLimit / len(days)
		for _, day := range days {
			have := 0
			for _, item := range raw {
				if !item.CapturedAt.Before(day[0]) && item.CapturedAt.Before(day[1]) {
					have++
				}
			}
			if have >= perDay || len(raw) >= rawLimit {
				continue
			}
			items, more, err := c.recentPlanEvidenceWithCoverage(ctx, plan, day[0], day[1], recapSegmentsInWindow(segments, day[0], day[1]), perDay)
			if err != nil {
				return nil, false, err
			}
			sampled = sampled || more
			for _, item := range items {
				if !seenRaw[item.SourceID] && have < perDay && len(raw) < rawLimit {
					raw = append(raw, item)
					seenRaw[item.SourceID] = true
					have++
				}
			}
		}
	}
	// Sparse periods should not waste the remaining source slots. Preserve the
	// distributed picks and only fill unused slots from recent evidence.
	if len(raw) < rawLimit {
		items, more, err := c.recentPlanEvidenceWithCoverage(ctx, plan, start, end, segments, rawLimit)
		if err != nil {
			return nil, false, err
		}
		sampled = sampled || more
		for _, item := range items {
			if !seenRaw[item.SourceID] && len(raw) < rawLimit {
				raw = append(raw, item)
				seenRaw[item.SourceID] = true
			}
		}
	}
	raw, err = c.compactRecapSources(ctx, raw)
	if err != nil {
		return nil, false, err
	}
	candidates = append(candidates, raw...)
	// Sign-in screens are chrome; hour recaps and other captures in the same
	// window are the substance when any exist.
	candidates = demoteAuthenticationPages(plan.Question, candidates)
	var leading []assistant.Evidence
	rollupLimited := false
	if len(rollups) > 0 {
		leading, rollupLimited = selectRecapSummaries(rollups)
	}

	var selected []assistant.Evidence
	var limited bool
	if end.Sub(start) > 24*time.Hour {
		// A long period reads as a timeline: every day with saved items is
		// represented before any day is represented twice, oldest first.
		selected, limited = assistant.DayBalancedEvidence(candidates, assistant.MaxEvidenceItems-len(leading), zone)
		if diagnosis != nil {
			diagnosis.Chronological = true
		}
	} else {
		selected, limited = assistant.TimeDistributedEvidence(candidates, assistant.MaxEvidenceItems-len(leading))
	}
	return append(leading, selected...), sampled || limited || rollupLimited, nil
}

// recapLocalDays splits a period at local midnights. It returns nil when the
// period has more days than limit, because then no day can be given a share.
func recapLocalDays(start, end time.Time, zone *time.Location, limit int) [][2]time.Time {
	var days [][2]time.Time
	for from := start; from.Before(end); {
		if len(days) == limit {
			return nil
		}
		local := from.In(zone)
		next := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, zone)
		if !next.After(from) || next.After(end) {
			next = end
		}
		days = append(days, [2]time.Time{from, next})
		from = next
	}
	return days
}

func recapSegmentsInWindow(segments []activity.Segment, start, end time.Time) []activity.Segment {
	var out []activity.Segment
	for _, segment := range segments {
		if segment.WallStart.Before(end) && segment.WallEnd.After(start) {
			if segment.WallStart.Before(start) {
				segment.WallStart = start
			}
			if segment.WallEnd.After(end) {
				segment.WallEnd = end
			}
			out = append(out, segment)
		}
	}
	return out
}

// appLookbackDays is how far a question about an app looks back for the last
// day the app was used.
const appLookbackDays = 14

// lastUsedDayRecap answers "what did I do in Terminal" on a day Terminal was
// not used. It recaps the last earlier day that holds activity in the named
// app or website and records that day, so the answer can say which day it
// shows.
func (c *Client) lastUsedDayRecap(ctx context.Context, plan assistant.Plan, today time.Time, zone *time.Location, diagnosis *assistant.Diagnosis) ([]assistant.Evidence, error) {
	if _, ok := c.planActivity(); !ok {
		return nil, nil
	}
	start, end, scoped, looked, err := lastUsedWindow(plan, today, zone, func(start, end time.Time) ([]activity.Segment, error) {
		return c.windowSegments(ctx, start, end, MaxActivityReportSegments)
	})
	if err != nil {
		return nil, err
	}
	if len(scoped) == 0 {
		if looked == appLookbackDays {
			diagnosis.LookedBackDays = looked
		}
		return nil, nil
	}
	day := plan
	day.Scope = assistant.Scope{Start: start, End: end, Label: "on " + start.Format("Monday 2 January")}
	found := *diagnosis
	evidence, sampled, err := c.recapEvidenceWithDiagnosis(ctx, day, start, end, scoped, &found)
	if err != nil || len(evidence) == 0 {
		return nil, err
	}
	*diagnosis = found
	diagnosis.RecapSampled, diagnosis.SourcesInScope, diagnosis.LastUsedDay = sampled, uniqueSources(scoped), start
	return evidence, nil
}

// lastUsedWindow finds the last local day before today, at most
// appLookbackDays back, on which list returns activity in the plan's app or
// website. looked is how many days it ruled out. A day that holds more
// activity than one read may list ends the search with nothing ruled out:
// whether the app was used that day is unknown, so no earlier day can be
// called the last one.
func lastUsedWindow(plan assistant.Plan, today time.Time, zone *time.Location, list func(start, end time.Time) ([]activity.Segment, error)) (start, end time.Time, scoped []activity.Segment, looked int, err error) {
	local := today.In(zone)
	for back := 1; back <= appLookbackDays; back++ {
		start = time.Date(local.Year(), local.Month(), local.Day()-back, 0, 0, 0, 0, zone)
		end = time.Date(local.Year(), local.Month(), local.Day()-back+1, 0, 0, 0, 0, zone)
		segments, err := list(start, end)
		var bound *storage.StoreError
		if errors.As(err, &bound) && bound.Code == storage.Invalid {
			return time.Time{}, time.Time{}, nil, 0, nil
		}
		if err != nil {
			return time.Time{}, time.Time{}, nil, 0, err
		}
		if scoped = filterSegments(segments, plan); len(scoped) > 0 {
			return start, end, scoped, back - 1, nil
		}
	}
	return time.Time{}, time.Time{}, nil, appLookbackDays, nil
}
