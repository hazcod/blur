package durable

import (
	"context"
	"github.com/hazcod/blur/internal/chronicle"
)

// PutChronicle seeds legacy rows only in durable package tests. Production
// publication is available exclusively through PutPreparedChronicle.
func (s *Store) PutChronicle(ctx context.Context, summary chronicle.Summary) error {
	return s.putChronicle(ctx, summary, nil)
}
