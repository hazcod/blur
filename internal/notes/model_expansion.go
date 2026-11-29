package notes

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/model"
)

// A full response or an underfilled response to several clear commitments may
// have omitted later suggestions. Retain the original validated response and
// inspect both sides only at an explicit line boundary.
func expandSaturatedNoteSuggestions(ctx context.Context, extractor Extractor, source capture.SanitizedObservation, original []Proposal, remainingCalls *int) ([]Proposal, bool, error) {
	leftText, rightText, ok := splitSaturatedNoteText(source.Text())
	if !ok || remainingCalls == nil || *remainingCalls < 2 || optionalNoteBudgetExpired(ctx) {
		return original, true, nil
	}
	left, err := capture.SanitizeObservation(source.AppID(), source.Domain(), leftText, MaxNoteBytes)
	if err != nil {
		return nil, false, ErrInvalid
	}
	right, err := capture.SanitizeObservation(source.AppID(), source.Domain(), rightText, MaxNoteBytes)
	if err != nil {
		return nil, false, ErrInvalid
	}
	first, firstIncomplete, err := extractNoteSuggestions(ctx, extractor, left, remainingCalls)
	if err != nil {
		if isOptionalSplitBudgetFailure(ctx, err) {
			return original, true, nil
		}
		return nil, false, err
	}
	combined := mergeModelSuggestions(original, first)
	if *remainingCalls <= 0 || optionalNoteBudgetExpired(ctx) {
		return combined, true, nil
	}
	second, secondIncomplete, err := extractNoteSuggestions(ctx, extractor, right, remainingCalls)
	if err != nil {
		if isOptionalSplitBudgetFailure(ctx, err) {
			return combined, true, nil
		}
		return nil, false, err
	}
	return mergeModelSuggestions(combined, second), firstIncomplete || secondIncomplete, nil
}

func optionalNoteBudgetExpired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) <= 5*time.Second
}

// These cues select extra model review; they do not create a task by
// themselves. Stop after two because only the existence of multiple lines is
// needed to decide whether to subdivide this request.
func countCommitmentLines(text string) int {
	count := 0
	for offset := 0; offset < len(text); {
		end := strings.IndexByte(text[offset:], '\n')
		next := len(text)
		if end >= 0 {
			end += offset
			next = end + 1
		} else {
			end = len(text)
		}
		line := strings.ToLower(strings.TrimSpace(text[offset:end]))
		offset = next
		if strings.HasPrefix(line, ">") || strings.HasPrefix(line, "- [ ]") || strings.HasPrefix(line, "todo:") || strings.HasPrefix(line, "reminder:") || strings.HasPrefix(line, "remind me to ") {
			continue
		}
		for _, cue := range []string{"i will ", "i'll ", "i’ll ", "i need to ", "i must ", "we will ", "we'll ", "we’ll ", "we need to ", "we must ", "ik zal ", "ik moet ", "wij moeten ", "we moeten ", "we zullen "} {
			position := -1
			if strings.HasPrefix(line, cue) {
				position = 0
			} else if at := strings.Index(line, " "+cue); at >= 0 {
				position = at + 1
			}
			if position >= 0 {
				rest := strings.TrimSpace(line[position+len(cue):])
				if strings.HasPrefix(rest, "not ") || strings.HasPrefix(rest, "never ") || strings.HasPrefix(rest, "no longer ") || strings.HasPrefix(rest, "niet ") || strings.HasPrefix(rest, "nooit ") {
					break
				}
				count++
				if count == 2 {
					return count
				}
				break
			}
		}
	}
	return count
}

func isOptionalSplitBudgetFailure(ctx context.Context, err error) bool {
	return ctx.Err() == nil && errors.Is(err, ErrModelBudget) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, model.ErrBackgroundPreempted)
}

func splitSaturatedNoteText(text string) (string, string, bool) {
	middle, boundary, distance := len(text)/2, -1, len(text)+1
	for i := 0; i < len(text); i++ {
		if text[i] != '\n' || i == 0 || i+1 == len(text) {
			continue
		}
		d := i + 1 - middle
		if d < 0 {
			d = -d
		}
		if d < distance {
			boundary, distance = i+1, d
		}
	}
	if boundary < 0 || strings.TrimSpace(text[:boundary]) == "" || strings.TrimSpace(text[boundary:]) == "" {
		return "", "", false
	}
	return text[:boundary], text[boundary:], true
}
