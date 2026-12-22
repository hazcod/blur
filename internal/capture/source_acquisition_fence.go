package capture

import (
	"context"
	"errors"
)

// ErrSourceAcquisitionSuperseded indicates that source deletion intervened
// after an acquisition began. Its content must not be published or notified.
var ErrSourceAcquisitionSuperseded = errors.New("capture: source acquisition superseded")

// SourceAcquisitionDomain identifies one live store instance. Its identity is
// process-local and contains no key material or source data.
//
// The blank byte gives the type a size. The identity is the pointer, and
// allocations of an empty struct may all share one address.
type SourceAcquisitionDomain struct{ _ byte }

type SourceAcquisitionFence struct {
	domain *SourceAcquisitionDomain
	epoch  uint64
}

func NewSourceAcquisitionDomain() *SourceAcquisitionDomain { return &SourceAcquisitionDomain{} }
func (d *SourceAcquisitionDomain) Fence(epoch uint64) SourceAcquisitionFence {
	return SourceAcquisitionFence{domain: d, epoch: epoch}
}
func (f SourceAcquisitionFence) Matches(domain *SourceAcquisitionDomain, epoch uint64) bool {
	return domain != nil && f.domain == domain && f.epoch == epoch
}

type sourceAcquisitionFenceKey struct{}

func WithSourceAcquisitionFence(ctx context.Context, fence SourceAcquisitionFence) context.Context {
	return context.WithValue(ctx, sourceAcquisitionFenceKey{}, fence)
}
func SourceAcquisitionFenceFrom(ctx context.Context) (SourceAcquisitionFence, bool) {
	if ctx == nil {
		return SourceAcquisitionFence{}, false
	}
	fence, present := ctx.Value(sourceAcquisitionFenceKey{}).(SourceAcquisitionFence)
	return fence, present
}
