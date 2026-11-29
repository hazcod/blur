package assistant

import (
	"context"
	"strings"
	"unicode/utf8"
)

const (
	excerptHeadBytes  = 1200
	excerptTailBytes  = 400
	excerptSentenceBy = 200
)

// documentEnds keeps only what an extractive answer needs from a streamed
// document: its beginning and its end. Memory use is constant in document size.
type documentEnds struct {
	head, tail string
	total      int
}

// Each reference covers a byte range in the immutable captured document.
// Only references overlapping the bounded head or tail buffers are retained.
type excerptPartRef struct {
	id         string
	start, end int
}

func excerptSourceIDs(refs []excerptPartRef, start, end int) []string {
	var ids []string
	seen := make(map[string]bool)
	for _, ref := range refs {
		if ref.end > start && ref.start < end && !seen[ref.id] {
			seen[ref.id] = true
			ids = append(ids, ref.id)
		}
	}
	return ids
}

// clipExcerptSources preserves a contiguous beginning or ending of the
// excerpt while limiting the number of original parts that it can quote.
func clipExcerptSources(text string, start int, refs []excerptPartRef, limit int, fromEnd bool) (string, int) {
	end := start + len(text)
	lo, hi := start, end
	seen := make(map[string]bool)
	for i := 0; i < len(refs); i++ {
		index := i
		if fromEnd {
			index = len(refs) - 1 - i
		}
		ref := refs[index]
		if ref.end <= start || ref.start >= end || seen[ref.id] {
			continue
		}
		if len(seen) == limit {
			if fromEnd {
				lo = max(lo, ref.end)
			} else {
				hi = min(hi, ref.start)
			}
			break
		}
		seen[ref.id] = true
	}
	if lo >= hi {
		return "", lo
	}
	raw := text[lo-start : hi-start]
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", lo
	}
	return trimmed, lo + strings.Index(raw, trimmed)
}

func (e *documentEnds) add(text string) {
	e.total += len(text)
	// The head buffer must hold the whole-document threshold so that any
	// document reported as whole is held completely.
	if limit := excerptHeadBytes + excerptTailBytes; len(e.head) < limit {
		room := limit - len(e.head)
		if room > len(text) {
			room = len(text)
		}
		e.head += text[:room]
	}
	e.tail += text
	if keep := excerptTailBytes + excerptSentenceBy; len(e.tail) > keep {
		e.tail = e.tail[len(e.tail)-keep:]
	}
}

// excerpt returns the first excerptHeadBytes and the last excerptTailBytes of
// the document, both cut on rune boundaries and, when a sentence end lies
// within excerptSentenceBy bytes of the cut, on that end. A document of at
// most excerptHeadBytes+excerptTailBytes bytes is returned whole.
func (e *documentEnds) excerpt() (head, tail string, whole bool) {
	if e.total <= excerptHeadBytes+excerptTailBytes {
		return strings.TrimSpace(e.head), "", true
	}
	head = e.head[:excerptHeadBytes]
	cut := len(head)
	for cut > 0 && cut < len(e.head) && !utf8.RuneStart(e.head[cut]) {
		cut--
	}
	head = e.head[:cut]
	if end := lastSentenceEnd(head, excerptSentenceBy); end > 0 {
		head = head[:end]
	}
	tail = e.tail[len(e.tail)-excerptTailBytes:]
	skip := 0
	for skip < len(tail) && !utf8.RuneStart(tail[skip]) {
		skip++
	}
	tail = tail[skip:]
	if start := firstSentenceStart(tail, excerptSentenceBy); start > 0 {
		tail = tail[start:]
	}
	return strings.TrimSpace(head), strings.TrimSpace(tail), false
}

func isSentenceEnd(text string, i int) bool {
	switch text[i] {
	case '.', '!', '?':
		return i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\n' || text[i+1] == '\t'
	}
	return false
}

// lastSentenceEnd returns the offset just after the last sentence end within
// the final window bytes of text, or 0.
func lastSentenceEnd(text string, window int) int {
	for i := len(text) - 1; i >= 0 && i >= len(text)-window; i-- {
		if isSentenceEnd(text, i) {
			return i + 1
		}
	}
	return 0
}

// firstSentenceStart returns the offset of the first word after a sentence end
// found within the first window bytes of text, or 0.
func firstSentenceStart(text string, window int) int {
	for i := 0; i < len(text) && i < window; i++ {
		if isSentenceEnd(text, i) && i+1 < len(text) {
			j := i + 1
			for j < len(text) && (text[j] == ' ' || text[j] == '\n' || text[j] == '\t') {
				j++
			}
			return j
		}
	}
	return 0
}

// extractiveWholeDocument answers a whole-document request without any model.
// It reads the selected capture's authenticated parts through the normal
// reader, keeps only the beginning and end, and says plainly that this is an
// excerpt rather than a summary.
func (s *Service) extractiveWholeDocument(ctx context.Context, plan Plan, selected Evidence) (Result, error) {
	var ends documentEnds
	var headRefs, tailRefs []excerptPartRef
	var firstVisible, firstVisibleID string
	var partsRead, lastIndex int64 = 0, -1
	readOne := func(source Evidence) error {
		if source.Layer != LayerSource || !validSourceID(source.SourceID) || source.Text == "" || !utf8.ValidString(source.Text) || strings.ContainsRune(source.Text, 0) {
			return ErrContext
		}
		if selected.Document.PartCount > 0 {
			if source.Document.EditionID != selected.Document.EditionID || source.Document.Publication != selected.Document.Publication || source.Document.PartCount != selected.Document.PartCount || source.Document.TotalBytes != selected.Document.TotalBytes || source.Document.PartIndex != lastIndex+1 || source.Document.Start != int64(ends.total) || source.Document.End-source.Document.Start != int64(len(source.Text)) {
				return ErrContext
			}
		} else if partsRead != 0 || source.SourceID != selected.SourceID {
			return ErrContext
		}
		ref := excerptPartRef{id: source.SourceID, start: ends.total, end: ends.total + len(source.Text)}
		if firstVisible == "" {
			if visible := strings.TrimSpace(source.Text); visible != "" {
				firstVisible = strings.Clone(truncateUTF8(visible, excerptHeadBytes))
				firstVisibleID = source.SourceID
			}
		}
		if ref.start < excerptHeadBytes+excerptTailBytes {
			headRefs = append(headRefs, ref)
		}
		tailRefs = append(tailRefs, ref)
		keepFrom := ref.end - (excerptTailBytes + excerptSentenceBy)
		for len(tailRefs) > 0 && tailRefs[0].end <= keepFrom {
			tailRefs = tailRefs[1:]
		}
		lastIndex = source.Document.PartIndex
		partsRead++
		ends.add(source.Text)
		return ctx.Err()
	}
	if selected.Document.PartCount > 0 {
		reader, ok := s.retriever.(WholeDocumentPartReader)
		if !ok {
			return Result{}, ErrAskUnavailable
		}
		if err := reader.StreamWholeDocumentParts(ctx, selected, readOne); err != nil {
			return Result{}, err
		}
		if partsRead != selected.Document.PartCount || int64(ends.total) != selected.Document.TotalBytes {
			return Result{}, ErrContext
		}
	} else if err := readOne(selected); err != nil {
		return Result{}, err
	}
	head, tail, whole := ends.excerpt()
	if head == "" && tail == "" && firstVisible != "" {
		text := "No AI model is configured, so I can’t summarize this page. Here is a saved excerpt:\n\n“" + firstVisible + "”"
		return s.finishExtractiveDocument(ctx, plan, selected, text, []string{firstVisibleID})
	}
	headStart := 0
	if head != "" {
		headStart = strings.Index(ends.head, head)
		if headStart < 0 {
			return Result{}, ErrContext
		}
	}
	tailStart := 0
	if !whole && tail != "" {
		tailOffset := strings.LastIndex(ends.tail, tail)
		if tailOffset < 0 {
			return Result{}, ErrContext
		}
		tailStart = ends.total - len(ends.tail) + tailOffset
	}
	ids := excerptSourceIDs(headRefs, headStart, headStart+len(head))
	if !whole {
		ids = append(ids, excerptSourceIDs(tailRefs, tailStart, tailStart+len(tail))...)
	}
	ids = uniqueDocumentIDs(ids, len(ids))
	if len(ids) > MaxEvidenceItems {
		if whole {
			// A short document can still span more sources than can be cited.
			// Show its ends as an excerpt rather than claiming full coverage.
			cut := max(0, len(head)-excerptTailBytes)
			for cut < len(head) && !utf8.RuneStart(head[cut]) {
				cut++
			}
			tail, tailStart = head[cut:], headStart+cut
			whole = false
		}
		headLimit, tailLimit := MaxEvidenceItems/2, MaxEvidenceItems/2
		if head == "" {
			tailLimit = MaxEvidenceItems
		} else if tail == "" {
			headLimit = MaxEvidenceItems
		}
		head, headStart = clipExcerptSources(head, headStart, headRefs, headLimit, false)
		tail, tailStart = clipExcerptSources(tail, tailStart, tailRefs, tailLimit, true)
		ids = excerptSourceIDs(headRefs, headStart, headStart+len(head))
		ids = append(ids, excerptSourceIDs(tailRefs, tailStart, tailStart+len(tail))...)
		ids = uniqueDocumentIDs(ids, len(ids))
	}
	if len(ids) == 0 || len(ids) > MaxEvidenceItems || head == "" && tail == "" {
		return Result{}, ErrContext
	}
	var text strings.Builder
	text.WriteString("No AI model is configured, so I can’t summarize this page. ")
	if whole {
		text.WriteString("Here is its saved text:\n\n“" + head + "”")
	} else if head == "" {
		text.WriteString("Here is an excerpt of its end:\n\n“… " + tail + "”")
	} else if tail == "" {
		text.WriteString("Here is an excerpt of its beginning:\n\n“" + head + " …”")
	} else {
		text.WriteString("Here is an excerpt of its beginning and end:\n\n“" + head + " …”\n\n“… " + tail + "”")
	}
	return s.finishExtractiveDocument(ctx, plan, selected, text.String(), ids)
}

func (s *Service) finishExtractiveDocument(ctx context.Context, plan Plan, selected Evidence, text string, ids []string) (Result, error) {
	if selected.Partial {
		text += "\n\nThis page was only partially captured."
	}
	answer, err := ValidateAnswer(ModelAnswer{Text: text, SourceIDs: ids}, ids)
	if err != nil {
		return Result{}, err
	}
	sources, publication, err := s.reloadDocumentSources(ctx, plan, selected, ids)
	if err != nil {
		return Result{}, err
	}
	return Result{Answer: answer, Sources: sources, Direct: true, Plan: plan, Publication: publication, CoverageLimited: true}, nil
}
