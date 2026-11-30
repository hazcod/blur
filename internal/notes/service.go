// Package notes captures bounded user-authored evidence and turns it into
// bounded, source-linked proposals. Model output is never activated directly.
package notes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/model"
)

const (
	MaxNoteBytes        = capture.MaxObservationTextBytes
	MaxProposals        = 8
	MaxProposalBytes    = 512
	maxNoteExtractCalls = 128
)

var ErrInvalid = errors.New("notes: invalid note")

// ErrSuggestionCapacity means saved suggestions could not all fit in the
// current projection. The original source remains available for recovery.
var ErrSuggestionCapacity = errors.New("notes: suggestion projection is full")
var errInvalidModelSuggestions = errors.New("notes: invalid model suggestions")

type Kind string

const (
	Task     Kind = "task"
	Reminder Kind = "reminder"
	FollowUp Kind = "follow_up"
	Question Kind = "question"
)

type Proposal struct {
	ID        string    `json:"id"`
	Kind      Kind      `json:"kind"`
	Text      string    `json:"text"`
	Due       string    `json:"due,omitempty"`
	SourceID  string    `json:"source_id"`
	CreatedAt time.Time `json:"created_at"`
	Confirmed bool      `json:"confirmed"`
}

type Repository interface {
	SaveNote(context.Context, capture.SanitizedObservation, time.Time) error
	// SaveProposals is idempotent by proposal identity. A capacity error leaves
	// the submitted batch unchanged so callers may retry smaller pages.
	SaveProposals(context.Context, string, []Proposal) error
}

// Extractor may use a configured local or explicitly authorized model. The
// note passed to it is already bounded, redacted, and stored locally.
type Extractor interface {
	Extract(context.Context, capture.SanitizedObservation) ([]Proposal, error)
}

type ProcessingState string

const (
	ProcessingDeterministic          ProcessingState = "deterministic"
	ProcessingModel                  ProcessingState = "model_processed"
	ProcessingModelIncomplete        ProcessingState = "model_incomplete"
	ProcessingUnavailable            ProcessingState = "model_unavailable"
	ProcessingInvalidOutput          ProcessingState = "invalid_output"
	ProcessingBudget                 ProcessingState = "model_budget_exceeded"
	ProcessingSuggestionsUnavailable ProcessingState = "suggestions_unavailable"
	ProcessingSuggestionCapacity     ProcessingState = "suggestion_capacity"
	ProcessingQueued                 ProcessingState = "model_queued"
)

type Result struct {
	SourceID       string          `json:"source_id"`
	CreatedAt      time.Time       `json:"created_at"`
	Proposals      []Proposal      `json:"proposals"`
	ProposalsPaged bool            `json:"proposals_paged,omitempty"` // receipt may omit suggestions saved in later pages
	Processing     ProcessingState `json:"processing"`
	// SaveDay is local queue metadata; it is not included in API receipts.
	SaveDay            string    `json:"-"`
	SaveStart          time.Time `json:"-"`
	SaveEnd            time.Time `json:"-"`
	DurableWork        bool      `json:"-"`
	deterministicCount int
	deterministicValid bool
}

type Service struct {
	mu          sync.RWMutex
	repository  Repository
	extractor   Extractor
	modelCtx    context.Context
	cancelModel context.CancelFunc
	now         func() time.Time
}

func NewService(repository Repository, extractor Extractor, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	modelCtx, cancelModel := context.WithCancel(context.Background())
	return &Service{repository: repository, extractor: extractor, modelCtx: modelCtx, cancelModel: cancelModel, now: now}
}

// SetExtractor applies an explicit user model setting. Reconfiguration
// cancels in-flight extraction before the new setting takes effect.
func (s *Service) SetExtractor(extractor Extractor) {
	if s == nil {
		return
	}
	modelCtx, cancelModel := context.WithCancel(context.Background())
	s.mu.Lock()
	oldCancel, oldExtractor := s.cancelModel, s.extractor
	s.extractor, s.modelCtx, s.cancelModel = extractor, modelCtx, cancelModel
	s.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	if closer, ok := oldExtractor.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (s *Service) AIConfigured() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.extractor != nil
}

func (s *Service) Add(ctx context.Context, text string) (Result, error) {
	return s.add(ctx, text, true, false)
}

// AddReceipt acknowledges encrypted source persistence and deterministic
// suggestions without invoking the configured extractor. It starts no work
// after returning. Callers may notify consent-gated background task/Library
// workers using the returned SourceID; Add remains the synchronous extraction API.
func (s *Service) AddReceipt(ctx context.Context, text string) (Result, error) {
	return s.add(ctx, text, false, false)
}

// AddReceiptForProcessing atomically accepts optional background processing
// when the repository supports durable work. Callers must check consent first.
func (s *Service) AddReceiptForProcessing(ctx context.Context, text string) (Result, error) {
	return s.add(ctx, text, false, true)
}

func (s *Service) add(ctx context.Context, text string, extract, processing bool) (Result, error) {
	if s == nil || s.repository == nil || ctx == nil || ctx.Err() != nil || len(text) == 0 || len(text) > MaxNoteBytes || !utf8.ValidString(text) || strings.TrimSpace(text) == "" || strings.ContainsRune(text, 0) {
		return Result{}, ErrInvalid
	}
	at := s.now()
	if at.IsZero() {
		return Result{}, ErrInvalid
	}
	observation, err := capture.SanitizeObservation("sh.blur.notes", "local", text, MaxNoteBytes)
	if err != nil || observation.Truncated() {
		return Result{}, ErrInvalid
	}
	durableWork := false
	if documents, ok := s.repository.(interface {
		SaveNoteDocumentForProcessing(context.Context, capture.SanitizedObservation, time.Time) (capture.SanitizedObservation, error)
	}); ok && processing {
		observation, err = documents.SaveNoteDocumentForProcessing(ctx, observation, at)
		durableWork = err == nil
		if err != nil {
			return Result{}, err
		}
	} else if documents, ok := s.repository.(interface {
		SaveNoteDocument(context.Context, capture.SanitizedObservation, time.Time) (capture.SanitizedObservation, error)
	}); ok {
		observation, err = documents.SaveNoteDocument(ctx, observation, at)
		if err != nil {
			return Result{}, err
		}
	} else if err := s.repository.SaveNote(ctx, observation, at); err != nil {
		return Result{}, err
	}
	// Capture the saved occurrence's day before optional model work can outlive
	// a time-zone change. The original source can also have later sightings.
	writer, saveStart, saveEnd, writerErr := s.noteSaveProposalWriter(ctx, observation.ContentID(), at)
	result, generation, _ := s.prepare(ctx, observation, at, extract)
	if !saveStart.IsZero() {
		result.SaveDay, result.SaveStart, result.SaveEnd = saveStart.Format("2006-01-02"), saveStart, saveEnd
		result.DurableWork = durableWork
	}
	if extract {
		// Cancellation alone cannot retire an uncooperative provider. Serialize
		// model-derived persistence with SetExtractor, preserving only local
		// deterministic suggestions if its generation has already changed.
		s.mu.RLock()
		defer s.mu.RUnlock()
		if (result.Processing == ProcessingModel || result.Processing == ProcessingModelIncomplete) && (s.modelCtx != generation || generation.Err() != nil || ctx.Err() != nil) {
			result.Processing = ProcessingUnavailable
			result.Proposals, result.deterministicValid = deterministic(observation.Text(), observation.ContentID(), at)
			result.deterministicCount = len(result.Proposals)
		}
	}
	if result.deterministicValid {
		if writerErr != nil {
			result.Processing = ProcessingSuggestionsUnavailable
		} else if writerErr == nil {
			if err := s.savePreparedSuggestionsWithWriter(ctx, observation, at, &result, writer); err != nil {
				result.Processing = suggestionSaveState(err)
				if !extract && !errors.Is(err, ErrSuggestionCapacity) {
					result.Processing = ProcessingSuggestionsUnavailable
				}
			}
		}
	}
	return result, nil
}

func (s *Service) prepare(ctx context.Context, observation capture.SanitizedObservation, at time.Time, extract bool) (Result, context.Context, error) {
	var deferred error
	proposals, valid := deterministic(observation.Text(), observation.ContentID(), at)
	state := ProcessingDeterministic
	if !valid {
		proposals = nil
		state = ProcessingInvalidOutput
	}
	deterministicCount := len(proposals)
	s.mu.RLock()
	extractor, modelCtx := s.extractor, s.modelCtx
	s.mu.RUnlock()
	if valid && extract && extractor != nil && ctx.Err() == nil && modelCtx.Err() == nil {
		modelRequestCtx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(modelCtx, cancel)
		remainingCalls := maxNoteExtractCalls
		suggestions, incomplete, modelErr := extractNoteSuggestions(modelRequestCtx, extractor, observation, &remainingCalls)
		stop()
		cancel()
		if modelErr != nil {
			if errors.Is(modelErr, model.ErrBackgroundPreempted) {
				deferred = modelErr
			}
			if errors.Is(modelErr, errInvalidModelSuggestions) {
				state = ProcessingInvalidOutput
			} else if errors.Is(modelErr, ErrModelBudget) {
				state = ProcessingBudget
			} else {
				state = ProcessingUnavailable
			}
		} else {
			state = ProcessingModel
			if incomplete {
				state = ProcessingModelIncomplete
			}
			for _, proposal := range suggestions {
				if proposal.Kind == Question && !meetingContext(observation.Text()) {
					continue
				}
				proposal.SourceID = observation.ContentID()
				proposal.CreatedAt = at
				proposal.Confirmed = false
				proposal.ID = proposalID(proposal.SourceID, proposal.Kind, proposal.Text)
				proposals = appendUnique(proposals, proposal)
			}
		}
	}
	return Result{SourceID: observation.ContentID(), CreatedAt: at, Proposals: proposals, Processing: state, deterministicCount: deterministicCount, deterministicValid: valid}, modelCtx, deferred
}

// extractNoteSuggestions retries a context-budget refusal by splitting the
// already-sanitized note at UTF-8/newline boundaries. The saved source is
// never replaced by these temporary model inputs; prepare() rebinds accepted
// proposals to the original source ID and timestamp.
func extractNoteSuggestions(ctx context.Context, extractor Extractor, observation capture.SanitizedObservation, remainingCalls *int) ([]Proposal, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if remainingCalls == nil || *remainingCalls <= 0 {
		return nil, false, ErrModelBudget
	}
	if budgeted, ok := extractor.(interface{ MaxNoteInputBytes() int }); ok {
		maxInput := budgeted.MaxNoteInputBytes()
		if maxInput <= 0 || (len(observation.Text())+maxInput-1)/maxInput > *remainingCalls {
			return nil, false, ErrModelBudget
		}
	}
	proposals, err := extractor.Extract(ctx, observation)
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, model.ErrBackgroundPreempted) {
		return nil, false, err
	}
	if !errors.Is(err, ErrModelBudget) {
		*remainingCalls--
	}
	if err == nil {
		validated, ok := validateModelOutput(proposals)
		if !ok {
			return nil, false, errInvalidModelSuggestions
		}
		commitments := countCommitmentLines(observation.Text())
		if len(validated) < MaxProposals && commitments < 2 {
			return validated, len(validated) == 0 && commitments > 0, nil
		}
		return expandSaturatedNoteSuggestions(ctx, extractor, observation, validated, remainingCalls)
	}
	if !errors.Is(err, ErrModelBudget) {
		return nil, false, err
	}
	leftText, rightText, ok := splitNoteText(observation.Text())
	if !ok {
		return nil, false, err
	}
	left, err := capture.SanitizeObservation(observation.AppID(), observation.Domain(), leftText, MaxNoteBytes)
	if err != nil {
		return nil, false, ErrInvalid
	}
	right, err := capture.SanitizeObservation(observation.AppID(), observation.Domain(), rightText, MaxNoteBytes)
	if err != nil {
		return nil, false, ErrInvalid
	}
	first, firstIncomplete, err := extractNoteSuggestions(ctx, extractor, left, remainingCalls)
	if err != nil {
		return nil, false, err
	}
	second, secondIncomplete, err := extractNoteSuggestions(ctx, extractor, right, remainingCalls)
	if err != nil {
		// The first chunk was independently validated. Preserve it when later
		// work cannot fit the bounded model budget, and disclose that the note
		// was not fully processed. Cancellation and preemption still abort the
		// whole operation so a stale or interrupted request cannot publish.
		if ctx.Err() == nil && errors.Is(err, ErrModelBudget) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, model.ErrBackgroundPreempted) {
			return first, true, nil
		}
		return nil, false, err
	}
	return mergeModelSuggestions(first, second), firstIncomplete || secondIncomplete, nil
}

func mergeModelSuggestions(first, second []Proposal) []Proposal {
	hasQuestion := false
	for _, proposal := range first {
		hasQuestion = hasQuestion || proposal.Kind == Question
	}
	for _, proposal := range second {
		if proposal.Kind == Question {
			if hasQuestion {
				continue
			}
			hasQuestion = true
		}
		first = appendUnique(first, proposal)
	}
	return first
}

func splitNoteText(text string) (string, string, bool) {
	if len(text) < 2 {
		return "", "", false
	}
	middle := len(text) / 2
	for middle > 0 && middle < len(text) && !utf8.RuneStart(text[middle]) {
		middle--
	}
	if middle == 0 || middle >= len(text) {
		return "", "", false
	}
	minBoundary, maxBoundary := len(text)/4, len(text)*3/4
	leftNewline := strings.LastIndexByte(text[minBoundary:middle], '\n')
	if leftNewline >= 0 {
		middle = minBoundary + leftNewline + 1
	} else if relative := strings.IndexByte(text[middle:maxBoundary], '\n'); relative >= 0 {
		middle += relative + 1
	}
	for middle > 0 && middle < len(text) && !utf8.RuneStart(text[middle]) {
		middle--
	}
	if middle <= 0 || middle >= len(text) {
		return "", "", false
	}
	return text[:middle], text[middle:], true
}

func meetingContext(text string) bool {
	text = strings.ToLower(text)
	for _, cue := range []string{"meeting", "standup", "stand-up", "retrospective", "workshop", "interview", "1:1", "one-on-one", "sync with", "call with", "met with", "meeting with", "discussed with"} {
		if strings.Contains(text, cue) {
			return true
		}
	}
	return false
}

func deterministic(text, sourceID string, at time.Time) ([]Proposal, bool) {
	var out []Proposal
	for offset := 0; offset < len(text); {
		end := strings.IndexByte(text[offset:], '\n')
		next := len(text)
		if end >= 0 {
			end += offset
			next = end + 1
		} else {
			end = len(text)
		}
		p, present, valid := deterministicLine(text[offset:end], sourceID, at)
		if !valid {
			return nil, false
		}
		offset = next
		if !present {
			continue
		}
		out = appendUnique(out, p)
		if len(out) >= MaxProposals {
			break
		}
	}
	return out, true
}

func deterministicLine(line, sourceID string, at time.Time) (Proposal, bool, bool) {
	line = strings.TrimSpace(line)
	var candidate string
	kind := Task
	lower := strings.ToLower(line)
	switch {
	case strings.HasPrefix(lower, "- [ ]"):
		candidate = strings.TrimSpace(strings.TrimPrefix(line, "- [ ]"))
	case strings.HasPrefix(lower, "todo:"):
		candidate = strings.TrimSpace(line[len("todo:"):])
	case strings.HasPrefix(lower, "reminder:"):
		kind = Reminder
		candidate = strings.TrimSpace(line[len("reminder:"):])
	case strings.HasPrefix(lower, "remind me to "):
		kind = Reminder
		candidate = strings.TrimSpace(line[len("remind me to "):])
	}
	if candidate == "" {
		return Proposal{}, false, true
	}
	if len(candidate) > MaxProposalBytes || !validProposalText(candidate) {
		return Proposal{}, false, false
	}
	p := Proposal{Kind: kind, Text: candidate, SourceID: sourceID, CreatedAt: at}
	p.ID = proposalID(sourceID, p.Kind, p.Text)
	return p, true, true
}

func validateModelOutput(proposals []Proposal) ([]Proposal, bool) {
	if len(proposals) > MaxProposals {
		return nil, false
	}
	out := make([]Proposal, 0, len(proposals))
	questions := 0
	for _, p := range proposals {
		if !validKind(p.Kind) || len(p.Text) > MaxProposalBytes || !validProposalText(p.Text) || len(p.Due) > 64 || strings.ContainsRune(p.Due, 0) {
			return nil, false
		}
		if p.Kind == Question {
			questions++
			if questions > 1 || p.Due != "" || !strings.HasSuffix(p.Text, "?") {
				return nil, false
			}
		}
		p.ID, p.SourceID, p.CreatedAt, p.Confirmed = "", "", time.Time{}, false
		out = append(out, p)
	}
	return out, true
}

func validKind(kind Kind) bool {
	return kind == Task || kind == Reminder || kind == FollowUp || kind == Question
}
func validProposalText(value string) bool {
	return len(value) > 0 && strings.TrimSpace(value) == value && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

func appendUnique(existing []Proposal, p Proposal) []Proposal {
	for _, old := range existing {
		if old.Kind == p.Kind && strings.EqualFold(old.Text, p.Text) && old.Due == p.Due {
			return existing
		}
	}
	return append(existing, p)
}

func proposalID(sourceID string, kind Kind, text string) string {
	return sourceID + ":" + string(kind) + ":" + shortDigest(text)
}

func shortDigest(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:8])
}
