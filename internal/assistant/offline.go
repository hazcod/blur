package assistant

import (
	"context"
	"encoding/json"
	"github.com/hazcod/blur/internal/model"
	"strconv"
	"strings"
	"time"
)

const timeScopeUncertainCopy = "This recording segment crosses the requested time window, so I can’t determine when each part was spoken."

// quotedEvidenceAnswer exposes saved evidence without pretending to have
// generated a synthesis. It shares the validated, bounded passage selection
// with model answers and keeps complete originals available for inspection.
func quotedEvidenceAnswer(question string, plan Plan, evidence []Evidence, diagnosis Diagnosis, contextLimit int) (Result, error) {
	subjects := technicalContextSubjects(plan, evidence)
	packed, err := packContextWithOptions(question, evidence, nil, contextLimit-MaxAnswerTokens-PromptTemplateReserve, contextOptions{balanced: plan.Kind == KindRecap || diagnosis.VoiceRequested || len(subjects) > 0, sampled: diagnosis.RecapSampled, chronological: plan.Kind == KindRecap && diagnosis.Chronological, technicalSubjects: subjects})
	if err != nil {
		return Result{}, err
	}
	var payload contextPayload
	if err := json.Unmarshal([]byte(packed.User), &payload); err != nil || len(payload.Evidence) != len(packed.SourceIDs) {
		return Result{}, ErrContext
	}
	byID := make(map[string]Evidence, len(evidence))
	for _, item := range evidence {
		if _, exists := byID[item.SourceID]; !exists {
			byID[item.SourceID] = item
		}
	}
	now := diagnosis.askedAt
	if now.IsZero() {
		now = time.Now()
	}
	var text strings.Builder
	voice := len(payload.Evidence) > 0
	for _, item := range payload.Evidence {
		voice = voice && item.AppID == "sh.blur.meetings" && strings.HasPrefix(item.App, "Voice transcript (")
	}
	if voice {
		text.WriteString("Voice transcript:\n\n“")
	} else {
		// Passages that only share some of the question's words are shown as
		// the closest matches, never as if they matched everything asked.
		if note := lastUsedNote(plan, diagnosis); note != "" {
			text.WriteString(note + ":\n\n")
		} else if note := outsidePeriodNote(diagnosis); note != "" {
			text.WriteString(note + ":\n\n")
		} else if diagnosis.TopicUnmatched {
			// These passages are what the named time or app holds, not matches.
			text.WriteString("I found no match for your words. These are the latest saved passages from the time or app you named:\n\n")
		} else if packedTermsRelaxed(evidence, packed.SourceIDs) {
			text.WriteString("Saved passages (the closest matches; not every word of your question appears in each):\n\n")
		} else {
			text.WriteString("Saved passages:\n\n")
		}
	}
	sources := make([]Evidence, 0, len(packed.SourceIDs))
	partial := false
	for i, item := range payload.Evidence {
		source, ok := byID[packed.SourceIDs[i]]
		if !ok {
			return Result{}, ErrContext
		}
		if voice {
			if i > 0 {
				text.WriteString(" ")
			}
			text.WriteString(item.Text)
		} else {
			if i > 0 {
				text.WriteString("\n\n")
			}
			text.WriteString("[" + strconv.Itoa(i+1) + "] ")
			if source.Origin == OriginTask && source.Task != nil {
				header, body := TaskPassage(source, now)
				text.WriteString(header + "\n" + body)
			} else {
				if header := passageHeader(source, now); header != "" {
					text.WriteString(header + "\n")
				}
				text.WriteString("“" + item.Text + "”")
			}
		}
		sources = append(sources, source)
		partial = partial || source.Partial
	}
	if voice {
		text.WriteString("”")
		if diagnosis.VoiceAssociationUnverified || packed.AssociationUnverified {
			text.WriteString("\n\nI can’t verify which website or video this recording came from.")
		}
	}
	if hasUncertainTimeScope(sources) {
		text.WriteString("\n\n" + timeScopeUncertainCopy)
	}
	if partial {
		text.WriteString("\n\nSome sources were only partially captured. Open a source to inspect the saved content.")
	}
	answer, err := ValidateAnswer(ModelAnswer{Text: technicalCoverageCopy(text.String(), packed.MissingTechnicalSubjects), SourceIDs: packed.SourceIDs}, packed.SourceIDs)
	if err != nil {
		return Result{}, err
	}
	diagnosis.TermsRelaxed = packedTermsRelaxed(evidence, packed.SourceIDs)
	return Result{TermsRelaxed: diagnosis.TermsRelaxed, Answer: answer, Sources: sources, Direct: true, Plan: plan, IndexingPending: diagnosis.IndexingPending, Omitted: packed.Omitted, Truncated: packed.Truncated, CoverageLimited: memoryCoverageLimited(plan, diagnosis, packed) || hasUncertainTimeScope(sources),
		ExcerptOnly: excerptOnly(plan, diagnosis, packed) && !hasUncertainTimeScope(sources)}, nil
}

func hasUncertainTimeScope(sources []Evidence) bool {
	for _, source := range sources {
		if source.TimeScopeUncertain {
			return true
		}
	}
	return false
}

// excerptOnly reports that the one limit on an answer is that its sources are
// quoted as the passages chosen from them. Nothing was left out for space,
// sampled or left unchecked, so no evidence is missing: the rest of each source
// can still be read.
func excerptOnly(plan Plan, diagnosis Diagnosis, packed PackedContext) bool {
	if packed.Truncated == 0 || packed.Excerpted != packed.Truncated {
		return false
	}
	packed.Truncated = 0
	return !memoryCoverageLimited(plan, diagnosis, packed)
}

func memoryCoverageLimited(plan Plan, diagnosis Diagnosis, packed PackedContext) bool {
	return len(packed.MissingTechnicalSubjects) > 0 || packed.AssociationUnverified || diagnosis.VoiceAssociationUnverified || diagnosis.VoiceRecallLimited || diagnosis.LibraryRecallLimited || diagnosis.SemanticIssue != "" || packed.Omitted > 0 || packed.Truncated > 0 || plan.Kind == KindRecap && (diagnosis.RecapSampled || diagnosis.RollupsDirty > 0)
}

// Never retain or display the rejected model answer. Recovery has no model call
// and uses the same real bounded evidence selection as ordinary offline recall.
func invalidGeneratedEvidence(ctx context.Context, question string, plan Plan, evidence []Evidence, retrieval Retrieval, personal PersonalContext, limit int, attempt PackedContext, inputTokens int) (Result, error) {
	return quotedGenerationFallback(ctx, question, plan, evidence, retrieval, personal, limit, attempt, inputTokens, "The model answer could not be verified.", GenerationInvalidResponse)
}

func unsupportedLanguageEvidence(ctx context.Context, question string, plan Plan, evidence []Evidence, retrieval Retrieval, personal PersonalContext, limit int, attempt PackedContext, inputTokens int) (Result, error) {
	return quotedGenerationFallback(ctx, question, plan, evidence, retrieval, personal, limit, attempt, inputTokens, "Apple’s on-device model does not support a language in this request. Saved passages are shown below.", GenerationUnsupportedLanguage)
}

func quotedGenerationFallback(ctx context.Context, question string, plan Plan, evidence []Evidence, retrieval Retrieval, personal PersonalContext, limit int, attempt PackedContext, inputTokens int, explanation, issue string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	result, err := quotedEvidenceAnswer(question, plan, evidence, retrieval.Diagnosis, limit)
	if err == ErrContext && len(question) > 1024 {
		// The model may have admitted a long, low-token question using native
		// counting, while the model-free quote packer has a conservative byte
		// budget. Retry selection with a bounded question prefix; the displayed
		// text and citations still come only from retrieved original evidence.
		result, err = quotedEvidenceAnswer(truncateUTF8(question, 1024), plan, evidence, retrieval.Diagnosis, limit)
		if err == nil {
			result.CoverageLimited, result.ExcerptOnly = true, false
		}
	}
	if err != nil {
		return Result{}, err
	}
	result.Answer.Text = explanation + "\n\n" + result.Answer.Text
	result.Answer, err = ValidateAnswer(ModelAnswer{Text: result.Answer.Text, SourceIDs: result.Answer.SourceIDs}, result.Answer.SourceIDs)
	if err != nil {
		return Result{}, err
	}
	result.GenerationIssue = issue
	result.InputTokens = inputTokens
	result.SentItems = len(attempt.SourceIDs)
	result.SentBytes = attempt.InputBytes
	result.AppliedRules = attempt.AppliedRules
	result.PreferencesOmitted = personal.Omitted + attempt.OmittedRules
	result.Targets = citedTargets(result.Answer.SourceIDs, append(append([]TargetRef(nil), personal.Targets...), retrieval.Targets...))
	result.CoverageLimited = result.CoverageLimited || result.Omitted > 0 || result.Truncated > 0
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return result, nil
}

// Only closed structural response failures recover. A wrapped/joined error can
// carry cancellation, consent, deletion or another failure and must propagate.
func invalidGroundedResponse(err error) bool {
	switch err {
	case ErrGeneratorResponse, ErrAnswer, model.ErrAppleResponse, model.ErrAppleInvalidOutput, model.ErrOllamaResponse, model.ErrCompatibleResponse, model.ErrAnthropicResponse:
		return true
	default:
		return false
	}
}

// packedTermsRelaxed reports whether any evidence item actually sent in the
// packed context matches only some of the question's words.
func packedTermsRelaxed(evidence []Evidence, packedIDs []string) bool {
	packed := make(map[string]bool, len(packedIDs))
	for _, id := range packedIDs {
		packed[id] = true
	}
	for _, item := range evidence {
		if item.TermsRelaxed && packed[item.SourceID] {
			return true
		}
	}
	return false
}

// lastUsedNote opens an answer about an app that was not used today: the
// evidence is from the last day it was used, and the person is told which. It
// has no closing punctuation.
func lastUsedNote(plan Plan, diagnosis Diagnosis) string {
	if diagnosis.LastUsedDay.IsZero() {
		return ""
	}
	return "Nothing saved from " + askedSource(plan) + " today. The last time was " + diagnosis.LastUsedDay.Format("Monday 2 January")
}

// outsidePeriodNote opens an answer whose evidence is not from the period the
// question named, because nothing in that period matched. It has no closing
// punctuation.
func outsidePeriodNote(diagnosis Diagnosis) string {
	if diagnosis.OutsidePeriod == "" {
		return ""
	}
	return "Nothing saved " + diagnosis.OutsidePeriod + " matches. Showing matches from any time instead"
}

// askedSource names the app or website a question is about.
func askedSource(plan Plan) string {
	switch {
	case len(plan.AppNames) > 0:
		return plan.AppNames[0]
	case len(plan.Domains) > 0:
		return plan.Domains[0]
	}
	return "that app"
}
