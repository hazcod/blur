package notes

import "time"

// PendingWork is an encrypted-store receipt for one accepted save day. It
// contains no note text; the source must be revalidated before model use.
type PendingWork struct {
	SourceID   string    `json:"source_id"`
	Date       string    `json:"date"`
	At         time.Time `json:"at"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Generation uint64    `json:"generation,omitempty"`
	ReceiptID  string    `json:"receipt_id,omitempty"`
}

// PendingWorkPage bounds a read by source records. A source can contain up to
// the existing per-source Today-date limit of work items.
type PendingWorkPage struct {
	Items []PendingWork
	Next  string
}
