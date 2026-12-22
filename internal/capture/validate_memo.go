package capture

import (
	"sync"
	"unicode/utf8"
)

// redactionChecked remembers content whose redaction was already proven in
// this process. Validate runs on every read at the storage boundary and the
// redactor reads a few megabytes a second, so a large page paid for its whole
// redaction again each time an answer, the index or a recap read it.
//
// A content ID is a SHA-256 over the redacted parts and the redactor version,
// and Validate proves the ID against the content before it looks here. The
// same ID therefore means the same parts and the same result.
var redactionChecked = newCheckedContent(8192)

// checkedContent is a bounded set of content IDs in two generations: a full
// recent generation becomes the old one, and the old one is dropped. An ID
// that is asked for moves back to the recent generation.
type checkedContent struct {
	mu          sync.Mutex
	limit       int
	recent, old map[string]struct{}
}

func newCheckedContent(limit int) *checkedContent {
	return &checkedContent{limit: max(limit, 1), recent: map[string]struct{}{}}
}

func (c *checkedContent) has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.recent[id]; ok {
		return true
	}
	if _, ok := c.old[id]; !ok {
		return false
	}
	c.addLocked(id)
	return true
}

func (c *checkedContent) add(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.addLocked(id)
}

func (c *checkedContent) addLocked(id string) {
	if _, ok := c.recent[id]; ok {
		return
	}
	if len(c.recent) >= c.limit {
		c.old, c.recent = c.recent, make(map[string]struct{}, c.limit)
	}
	c.recent[id] = struct{}{}
}

func (c *checkedContent) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.recent) + len(c.old)
}

// contextChecked remembers capture header contexts whose redaction was already
// proven. A header is validated by every read of its parts, so without this a
// titled capture would be redacted again each time it was read. The key covers
// the exact values, and only a context that passed is remembered.
var contextChecked = newCheckedContent(8192)

// checkContextRedaction is the whole check of a header context: bounds, shape
// and redaction. Tests replace it to count how often it runs.
var checkContextRedaction = func(title, role, name, path string) bool {
	return validTitle(title) && validFocusFields(role, name, path)
}

func validCaptureContext(title, role, name, path string) bool {
	// Refuse oversized fields before hashing them.
	if len(title) > MaxTitleBytes || len(role) > maxProfileRoleLen || len(name) > MaxFocusFieldBytes || len(path) > MaxFocusFieldBytes {
		return false
	}
	// JSON encoding would map distinct invalid UTF-8 onto one key.
	if !utf8.ValidString(title) || !utf8.ValidString(role) || !utf8.ValidString(name) || !utf8.ValidString(path) {
		return false
	}
	key := captureHash("blur.capture.context-check.v1", [4]string{title, role, name, path})
	if contextChecked.has(key) {
		return true
	}
	if !checkContextRedaction(title, role, name, path) {
		return false
	}
	contextChecked.add(key)
	return true
}
