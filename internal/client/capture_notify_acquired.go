//go:build linux || windows

package client

import (
	"time"

	"github.com/hazcod/blur/internal/capture"
	"github.com/hazcod/blur/internal/chronicle"
)

func (a *LocalApp) notifyAcquiredChronicleEvidence(observation capture.SanitizedObservation, at time.Time, receipt *chronicle.AcquisitionReceipt) {
	if a != nil && a.chronicleFeed != nil {
		a.chronicleFeed.AddAcquired(observation, at, receipt)
	}
}
