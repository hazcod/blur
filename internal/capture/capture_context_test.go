package capture

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/hazcod/blur/internal/privacy"
)

const (
	goldenHeaderBytes  = `{"version":1,"redaction_version":2,"app_id":"editor.app","domain":"example.test","source_key":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","family_id":"dd69c9e26aad6eedd29dddd121334090b0b4200a68ab576be820690e56d76f3b","capture_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","at":1796115600000000000}`
	goldenSummaryBytes = `{"version":1,"header":` + goldenHeaderBytes + `,"content_id":"98012adf2fe29ab6e56b2c000efde08896492506f2b48f62e8623fc8adbb60a4","payload":{"family_id":"dd69c9e26aad6eedd29dddd121334090b0b4200a68ab576be820690e56d76f3b","redaction_version":2,"root":"33599204c072c43fe48d27e356eda6339792e2e16da98714b72f4e0131678f63","parts":1,"bytes":27,"raw_bytes":27,"coverage":1,"counts":[]}}`
)

// fixedContextCapture builds a capture whose nonce and time are fixed, so its
// bytes can be pinned.
func fixedContextCapture(t *testing.T, set func(*CaptureBuilder)) ([]CapturePart, CaptureSummary) {
	t.Helper()
	key := strings.Repeat("a", 64)
	h := CaptureHeader{appID: "editor.app", domain: "example.test", sourceKey: key, familyID: captureFamilyID("editor.app", "example.test", key), captureID: strings.Repeat("b", 64), at: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), admission: true, redactionVersion: privacy.StreamVersion}
	b := &CaptureBuilder{header: h, stream: privacy.NewMappedStream(), state: captureBuildState{root: h.InitialRoot()}}
	if set != nil {
		set(b)
	}
	var parts []CapturePart
	sink := func(_ context.Context, p []CapturePart) error { parts = append(parts, p...); return nil }
	if err := b.Write(context.Background(), "The rollback owner is Mira.", sink); err != nil {
		t.Fatal(err)
	}
	s, err := b.Finish(context.Background(), CaptureComplete, sink)
	if err != nil {
		t.Fatal(err)
	}
	return parts, s
}

func setTestContext(t *testing.T) func(*CaptureBuilder) {
	return func(b *CaptureBuilder) {
		if err := b.SetContext("Release plan - Editor", "AXTextArea", "Body", "Compose > Message"); err != nil {
			t.Fatal(err)
		}
	}
}

func wantTestContext(t *testing.T, got interface {
	Title() string
	FocusedRole() string
	FocusedName() string
	FocusedPath() string
}) {
	t.Helper()
	if got.Title() != "Release plan - Editor" || got.FocusedRole() != "AXTextArea" || got.FocusedName() != "Body" || got.FocusedPath() != "Compose > Message" {
		t.Fatalf("context = %q %q %q %q", got.Title(), got.FocusedRole(), got.FocusedName(), got.FocusedPath())
	}
}

func TestCaptureWithoutContextKeepsVersionOneBytes(t *testing.T) {
	_, s := fixedContextCapture(t, nil)
	h, err := MarshalAuthenticatedCaptureHeader(s.Header())
	if err != nil || string(h) != goldenHeaderBytes {
		t.Fatalf("header bytes changed: %v %s", err, h)
	}
	b, err := MarshalAuthenticatedCaptureSummary(s)
	if err != nil || string(b) != goldenSummaryBytes {
		t.Fatalf("summary bytes changed: %v %s", err, b)
	}
}

func TestCaptureContextDoesNotChangeIdentity(t *testing.T) {
	plainParts, plain := fixedContextCapture(t, nil)
	parts, titled := fixedContextCapture(t, setTestContext(t))
	wantTestContext(t, titled.Header())
	if titled.ContentID() != plain.ContentID() || titled.Root() != plain.Root() || titled.Header().FamilyID() != plain.Header().FamilyID() || titled.Header().InitialRoot() != plain.Header().InitialRoot() || parts[0].Digest() != plainParts[0].Digest() {
		t.Fatal("context changed identity")
	}
}

func TestCaptureContextRoundTripsAsVersionTwo(t *testing.T) {
	_, s := fixedContextCapture(t, setTestContext(t))
	encoded, err := MarshalAuthenticatedCaptureHeader(s.Header())
	if err != nil || !strings.HasPrefix(string(encoded), `{"version":2,`) {
		t.Fatalf("header = %s %v", encoded, err)
	}
	h, err := RestoreAuthenticatedCaptureHeader(encoded)
	if err != nil {
		t.Fatal(err)
	}
	wantTestContext(t, h)
	encoded, err = MarshalAuthenticatedCaptureSummary(s)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := RestoreAuthenticatedCaptureSummary(encoded)
	if err != nil {
		t.Fatal(err)
	}
	wantTestContext(t, restored.Header())
}

func TestCaptureContextVersionMustMatchContent(t *testing.T) {
	_, s := fixedContextCapture(t, setTestContext(t))
	titledHeader, _ := MarshalAuthenticatedCaptureHeader(s.Header())
	titledSummary, _ := MarshalAuthenticatedCaptureSummary(s)
	long := strings.Repeat("t", MaxTitleBytes+1)
	bad := map[string][2]string{
		"version 1 with context":    {strings.Replace(string(titledHeader), `"version":2`, `"version":1`, 1), strings.Replace(string(titledSummary), `"header":{"version":2`, `"header":{"version":1`, 1)},
		"version 2 without context": {strings.Replace(goldenHeaderBytes, `"version":1`, `"version":2`, 1), strings.Replace(goldenSummaryBytes, `"header":{"version":1`, `"header":{"version":2`, 1)},
		"over-long title":           {strings.Replace(string(titledHeader), "Release plan - Editor", long, 1), strings.Replace(string(titledSummary), "Release plan - Editor", long, 1)},
		"unredacted title":          {strings.Replace(string(titledHeader), "Release plan - Editor", "password: hunter2hunter2", 1), strings.Replace(string(titledSummary), "Release plan - Editor", "password: hunter2hunter2", 1)},
		"invalid role":              {strings.Replace(string(titledHeader), "AXTextArea", "not a role", 1), strings.Replace(string(titledSummary), "AXTextArea", "not a role", 1)},
	}
	for name, encoded := range bad {
		if _, err := RestoreAuthenticatedCaptureHeader([]byte(encoded[0])); err == nil {
			t.Error(name, "header restored")
		}
		if _, err := RestoreAuthenticatedCaptureSummary([]byte(encoded[1])); err == nil {
			t.Error(name, "summary restored")
		}
	}
}

func TestCaptureContextNeverFailsACapture(t *testing.T) {
	_, s := fixedContextCapture(t, func(b *CaptureBuilder) {
		if err := b.SetContext("bad\x00title", "not a role", "\xff", "  Compose \n Header "); err != nil {
			t.Fatal(err)
		}
	})
	h := s.Header()
	if h.Title() != "" || h.FocusedRole() != "" || h.FocusedName() != "" || h.FocusedPath() != "Compose Header" {
		t.Fatalf("invalid fields kept: %q %q %q %q", h.Title(), h.FocusedRole(), h.FocusedName(), h.FocusedPath())
	}
	_, s = fixedContextCapture(t, func(b *CaptureBuilder) {
		if err := b.SetContext(strings.Repeat("t", 4096)+" password: hunter2hunter2", "AXTextArea", strings.Repeat("n", 4096), strings.Repeat("p", 4096)); err != nil {
			t.Fatal(err)
		}
	})
	encoded, err := MarshalAuthenticatedCaptureSummary(s)
	if err != nil || len(s.Header().Title()) != MaxTitleBytes || strings.Contains(string(encoded), "hunter2") {
		t.Fatalf("over-long context: %v %d", err, len(s.Header().Title()))
	}
	_, s = fixedContextCapture(t, func(b *CaptureBuilder) {
		if err := b.SetContext("Notes password: hunter2hunter2", "AXTextArea", "Body", ""); err != nil {
			t.Fatal(err)
		}
	})
	if encoded, err = MarshalAuthenticatedCaptureSummary(s); err != nil || strings.Contains(string(encoded), "hunter2") {
		t.Fatalf("secret in a title was stored: %v %s", err, encoded)
	}
	// A context that would leave the header invalid is dropped as a whole.
	plain := s.Header()
	plain.title, plain.focusedRole, plain.focusedName, plain.focusedPath = "", "", "", ""
	got := headerWithContext(plain, strings.Repeat("t", MaxTitleBytes+1), "AXTextArea", "Body", "")
	if got != plain {
		t.Fatal("invalid context was not dropped whole")
	}
}

func TestCaptureContextRefusedOnceHeaderIsUsed(t *testing.T) {
	sink := func(context.Context, []CapturePart) error { return nil }
	for name, use := range map[string]func(*CaptureBuilder){
		"header": func(b *CaptureBuilder) { b.Header() },
		"write":  func(b *CaptureBuilder) { _ = b.Write(context.Background(), "text", sink) },
		"abort":  func(b *CaptureBuilder) { b.Abort() },
	} {
		b := newTestCaptureBuilder(t)
		use(b)
		if err := b.SetContext("Late title", "", "", ""); err == nil || b.Header().Title() != "" {
			t.Error(name, "accepted a late context")
		}
		b.Abort()
	}
}

func TestCaptureEvidenceCarriesContext(t *testing.T) {
	parts, s := fixedContextCapture(t, setTestContext(t))
	publication := hex.EncodeToString(make([]byte, 32))
	part, err := CapturePartEvidence(s, parts[0], publication)
	if err != nil {
		t.Fatal(err)
	}
	wantTestContext(t, part)
	ranged, err := CaptureRangeEvidence(s, publication, 0, 0, parts[0].Text()[:3], parts[0].Origins())
	if err != nil {
		t.Fatal(err)
	}
	wantTestContext(t, ranged)
}

func TestCaptureBuilderReadsContextThroughBoundedReaders(t *testing.T) {
	read := func(title string, browser bool) CaptureHeader {
		b := newTestCaptureBuilder(t)
		defer b.Abort()
		b.readContext(context.Background(), func(context.Context) string { return title }, func(context.Context) (rawFocus, bool) {
			return rawFocus{role: "AXTextArea", name: "Body", ancestors: []string{"Compose", "Message"}}, true
		}, browser)
		return b.Header()
	}
	if h := read("Release plan - Editor", false); h.Title() != "Release plan - Editor" || h.FocusedRole() != "AXTextArea" || h.FocusedName() != "Body" || h.FocusedPath() != "Compose > Message" {
		t.Fatalf("context not read: %q %q", h.Title(), h.FocusedPath())
	}
	if h := read("Holiday plans (Incognito)", true); h.Title() != "" {
		t.Fatal("private browser title kept")
	}
	b := newTestCaptureBuilder(t)
	defer b.Abort()
	b.readContext(context.Background(), func(context.Context) string { panic("native") }, nil, false)
	if h := b.Header(); h.Title() != "" || h.ValidateForAdmission() != nil {
		t.Fatal("failed reader affected the capture")
	}
}

// countContextChecks gives one test its own memo and counts how often the
// redactor is run over a header context.
func countContextChecks(t *testing.T) *int {
	t.Helper()
	count := new(int)
	previousCheck, previousMemo := checkContextRedaction, contextChecked
	contextChecked = newCheckedContent(16)
	checkContextRedaction = func(title, role, name, path string) bool {
		*count++
		return previousCheck(title, role, name, path)
	}
	t.Cleanup(func() { checkContextRedaction, contextChecked = previousCheck, previousMemo })
	return count
}

// A titled summary is restored by every read of its parts. Its context is
// redacted once, when it first enters the process.
func TestCaptureContextRedactionIsCheckedOncePerContext(t *testing.T) {
	parts, s := fixedContextCapture(t, setTestContext(t))
	encoded, err := MarshalAuthenticatedCaptureSummary(s)
	if err != nil {
		t.Fatal(err)
	}
	count := countContextChecks(t)
	for range 5 {
		restored, err := RestoreAuthenticatedCaptureSummary(encoded)
		if err != nil {
			t.Fatal(err)
		}
		evidence, err := CapturePartEvidence(restored, parts[0], strings.Repeat("a", 64))
		if err != nil || evidence.Validate() != nil || restored.Header().Validate() != nil {
			t.Fatal("restored summary rejected", err)
		}
	}
	if *count != 1 {
		t.Fatalf("redactor ran %d times for one context", *count)
	}
	// A context that fails is rejected every time and never remembered, and a
	// remembered context does not vouch for another one.
	forged := []byte(strings.Replace(string(encoded), "Release plan - Editor", "password: hunter2hunter2", 1))
	for range 2 {
		if _, err := RestoreAuthenticatedCaptureSummary(forged); err == nil {
			t.Fatal("unredacted title restored")
		}
	}
	if *count != 3 {
		t.Fatalf("a failing context was remembered: %d checks", *count)
	}
}

// Escaping can make a title several times longer once it is stored. Such a
// context is dropped as a whole, so the records that embed the header keep
// their headroom and the capture is saved as if no title had been read.
func TestCaptureContextThatEscapingInflatesIsDropped(t *testing.T) {
	_, plain := fixedContextCapture(t, nil)
	_, inflated := fixedContextCapture(t, func(b *CaptureBuilder) {
		if err := b.SetContext(strings.Repeat("<", 4096), "AXTextArea", strings.Repeat("&", 4096), strings.Repeat(">", 4096)); err != nil {
			t.Fatal(err)
		}
	})
	h := inflated.Header()
	if h.Title() != "" || h.FocusedRole() != "" || h.FocusedName() != "" || h.FocusedPath() != "" {
		t.Fatalf("inflating context was kept: title %d bytes, role %q, name %d bytes, path %d bytes", len(h.Title()), h.FocusedRole(), len(h.FocusedName()), len(h.FocusedPath()))
	}
	want, err := MarshalAuthenticatedCaptureSummary(plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err := MarshalAuthenticatedCaptureSummary(inflated)
	if err != nil || string(got) != string(want) {
		t.Fatalf("summary differs from a capture without context: %v\n%s\n%s", err, got, want)
	}
	// An ordinary title with a few escaped characters stays.
	_, ordinary := fixedContextCapture(t, func(b *CaptureBuilder) {
		if err := b.SetContext("Q&A <draft> - Editor", "AXTextArea", "Body", "Compose > Message"); err != nil {
			t.Fatal(err)
		}
	})
	if ordinary.Header().Title() != "Q&A <draft> - Editor" || ordinary.Header().FocusedPath() != "Compose > Message" {
		t.Fatalf("ordinary context lost: %q %q", ordinary.Header().Title(), ordinary.Header().FocusedPath())
	}
}
