package client

import (
	"context"
	"errors"

	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/storage"
)

var ErrWholeDocumentUnavailable = errors.New("client: whole-document capture is unavailable")

// RetrieveWholeDocumentSources resolves the exact original parts named by a
// whole-document analysis. Ranked/date-scoped search is intentionally not used:
// it can omit a cited part even when it belongs to the selected publication.
func (c *Client) RetrieveWholeDocumentSources(ctx context.Context, selected assistant.Evidence, ids []string) ([]assistant.Evidence, assistant.PublicationGuard, error) {
	if c == nil || c.data == nil || ctx == nil || len(ids) == 0 || len(ids) > assistant.MaxEvidenceItems {
		return nil, nil, ErrInvalidRequest
	}
	// Saved parts are immutable: a capture that arrives while a long page is
	// read cannot edit them. Erasure and every other change reject the read.
	read, stable := c.beginAnswerPublication()
	if !stable {
		return nil, nil, ErrMemoryChanging
	}
	seen := make(map[string]bool, len(ids))
	sources := make([]assistant.Evidence, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if seen[id] {
			return nil, nil, ErrInvalidRequest
		}
		seen[id] = true
		source, found, err := storage.ReadSourceEvidence(ctx, c.data, id)
		if err != nil {
			return nil, nil, err
		}
		if !found || source.AppID() != selected.AppID || source.Domain() != selected.Domain || source.Truncated() != selected.Partial {
			return nil, nil, assistant.ErrWholeDocumentChanged
		}
		provenance, multipart := source.Provenance()
		if selected.Document.PartCount > 0 {
			if !multipart || provenance.EditionID != selected.Document.EditionID || provenance.FamilyID != selected.Document.FamilyID || provenance.Publication != selected.Document.Publication || provenance.PartCount != selected.Document.PartCount || provenance.TotalBytes != selected.Document.TotalBytes || uint8(provenance.Coverage) != selected.Document.Coverage || capture.CapturePartSourceID(provenance.EditionID, provenance.Publication, provenance.PartIndex) != id {
				return nil, nil, assistant.ErrWholeDocumentChanged
			}
		} else if multipart || id != selected.SourceID {
			return nil, nil, assistant.ErrWholeDocumentChanged
		}
		item := assistant.Evidence{SourceID: id, AppID: source.AppID(), AppName: selected.AppName, Domain: source.Domain(), Title: source.Title(), Text: source.Text(), Partial: source.Truncated(), CapturedAt: selected.CapturedAt, TimeUnknown: selected.TimeUnknown}
		if multipart {
			item.Document = assistant.DocumentProvenance{EditionID: provenance.EditionID, FamilyID: provenance.FamilyID, Publication: provenance.Publication, PartIndex: provenance.PartIndex, PartCount: provenance.PartCount, TotalBytes: provenance.TotalBytes, Start: provenance.Start, End: provenance.End, Coverage: uint8(provenance.Coverage)}
		}
		sources = append(sources, item)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !read.publish(c, func() {}) {
		return nil, nil, ErrMemoryChanging
	}
	return sources, &memoryAnswerPublication{client: c, read: read}, nil
}

// streamWholeDocumentParts yields one authenticated source part at a time.
// Publication binding and the capture chain are rechecked on each bounded
// page, so replacement, deletion, or a corrupt cursor cannot mix editions.
func (c *Client) StreamWholeDocumentParts(ctx context.Context, source assistant.Evidence, yield func(assistant.Evidence) error) error {
	if c == nil || c.data == nil || ctx == nil || yield == nil {
		return ErrInvalidRequest
	}
	provenance := source.Document
	if provenance.EditionID == "" || provenance.Publication == "" || provenance.PartCount < 1 || provenance.TotalBytes < 1 {
		return ErrWholeDocumentUnavailable
	}
	reader, ok := c.data.(storage.CapturePartsPageReader)
	if !ok {
		return ErrWholeDocumentUnavailable
	}
	var after int64 = -1
	var parts, bytes int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := reader.ReadCapturePartsPage(ctx, storage.CapturePartsPageRequest{
			EditionID: provenance.EditionID, Publication: provenance.Publication,
			After: after, Limit: storage.MaxCapturePartsPageRows,
		})
		if err != nil {
			return err
		}
		if len(page.Parts) == 0 && page.HasMore || page.Next < after || page.Next >= provenance.PartCount {
			return ErrInvalidRequest
		}
		for _, part := range page.Parts {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := part.Validate(); err != nil || part.Index() != after+1 {
				return ErrInvalidRequest
			}
			id := capture.CapturePartSourceID(provenance.EditionID, provenance.Publication, part.Index())
			if id == "" {
				return ErrInvalidRequest
			}
			partProvenance := provenance
			partProvenance.PartIndex = part.Index()
			partProvenance.Start = part.Offset()
			partProvenance.End = part.Offset() + int64(len(part.Text()))
			item := assistant.Evidence{
				SourceID: id, AppID: source.AppID, AppName: source.AppName, Domain: source.Domain,
				Text: part.Text(), Partial: source.Partial, CapturedAt: source.CapturedAt,
				TimeUnknown: source.TimeUnknown, Document: partProvenance,
			}
			if err := yield(item); err != nil {
				return err
			}
			after = part.Index()
			parts++
			bytes += int64(len(part.Text()))
		}
		if !page.HasMore {
			break
		}
		if page.Next != after || after < 0 {
			return ErrInvalidRequest
		}
	}
	if parts != provenance.PartCount || bytes != provenance.TotalBytes || after != provenance.PartCount-1 {
		return ErrInvalidRequest
	}
	return ctx.Err()
}
