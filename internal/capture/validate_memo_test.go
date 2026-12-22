package capture

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

// isolateCheckedContent gives one test its own memo of checked content.
func isolateCheckedContent(t *testing.T, limit int) {
	t.Helper()
	previous := redactionChecked
	redactionChecked = newCheckedContent(limit)
	t.Cleanup(func() { redactionChecked = previous })
}

func largeObservation(t *testing.T, seed string) SanitizedObservation {
	t.Helper()
	observation, err := SanitizeObservation("com.example.reader", "docs.example.org", strings.Repeat(seed+" moved the rollout to Thursday.\n", 4000), MaxObservationTextBytes)
	if err != nil {
		t.Fatal(err)
	}
	return observation
}

// A page is read back many times: by every answer that cites it, and by the
// index, the Library and the recaps. Its redaction is proven once.
func TestValidateProvesRedactionOncePerContent(t *testing.T) {
	isolateCheckedContent(t, 16)
	observation := largeObservation(t, "Mira")
	if redactionChecked.has(observation.ContentID()) {
		t.Fatal("content was remembered before it was validated")
	}
	for range 3 {
		if err := observation.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	if !redactionChecked.has(observation.ContentID()) {
		t.Fatal("validated content was not remembered")
	}
	other := largeObservation(t, "Finn")
	if redactionChecked.has(other.ContentID()) {
		t.Fatal("other content was remembered without being validated")
	}
}

// The memo is keyed by an ID that Validate first proves against the content,
// so remembered content cannot vouch for different text.
func TestValidateRejectsChangedTextUnderARememberedID(t *testing.T) {
	isolateCheckedContent(t, 16)
	observation := largeObservation(t, "Mira")
	if err := observation.Validate(); err != nil {
		t.Fatal(err)
	}
	const secret = "password: muchlongerfixture\n"
	forged := observation
	forged.text = secret + observation.text
	if forged.Validate() == nil {
		t.Fatal("text that does not match its remembered ID was accepted")
	}
	// With an ID of its own the unredacted text is rejected every time, and
	// is never remembered.
	forged.contentID = contentID(forged)
	for range 2 {
		if forged.Validate() == nil {
			t.Fatal("unredacted text was accepted")
		}
	}
	if redactionChecked.has(forged.contentID) {
		t.Fatal("unredacted content was remembered as checked")
	}
	if err := observation.Validate(); err != nil {
		t.Fatalf("the original stopped validating: %v", err)
	}
}

// A title is not part of the content ID, so it is checked on every call.
func TestValidateChecksTheTitleEvenForRememberedContent(t *testing.T) {
	isolateCheckedContent(t, 16)
	observation := largeObservation(t, "Mira").WithTitle("Rollout notes")
	if err := observation.Validate(); err != nil {
		t.Fatal(err)
	}
	observation.title = "password: muchlongerfixture"
	if observation.Validate() == nil {
		t.Fatal("an unredacted title was accepted for remembered content")
	}
}

func TestCheckedContentIsBounded(t *testing.T) {
	c := newCheckedContent(4)
	id := func(i int) string { return fmt.Sprintf("%064d", i) }
	for i := range 40 {
		c.add(id(i))
	}
	if c.has(id(0)) {
		t.Fatal("the oldest content was kept beyond the limit")
	}
	if !c.has(id(39)) {
		t.Fatal("the newest content was forgotten")
	}
	if n := c.size(); n > 8 {
		t.Fatalf("memo holds %d entries with a limit of 4 per generation", n)
	}
	// Content that keeps being read stays remembered.
	for i := 40; i < 80; i++ {
		c.add(id(i))
		if !c.has(id(39)) {
			t.Fatalf("content in use was forgotten after %d additions", i-39)
		}
	}
}

func TestValidateIsSafeFromManyReaders(t *testing.T) {
	isolateCheckedContent(t, 2)
	observations := []SanitizedObservation{largeObservation(t, "Mira"), largeObservation(t, "Finn"), largeObservation(t, "Jens"), largeObservation(t, "Dima")}
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 12 {
				if err := observations[(worker+i)%len(observations)].Validate(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
