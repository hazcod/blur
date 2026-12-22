package client

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-gui/goui/gui"
	"github.com/golang-gui/goui/ui"
	"github.com/hazcod/blur/internal/ingest"
	"github.com/hazcod/blur/internal/knowledge"
	"github.com/hazcod/blur/internal/knowledge/enrich"
	"github.com/hazcod/blur/internal/platform"
	"github.com/hazcod/blur/internal/profile"
)

// noDeletion only makes the delete buttons appear.
type noDeletion struct{ SourceDeleter }

// sharedButtonRow reports whether one container directly holds buttons with
// all of the given labels, so they sit side by side.
func sharedButtonRow(t *testing.T, view ui.View, want ...string) bool {
	t.Helper()
	found := false
	var walk func(gui.Widget)
	walk = func(widget gui.Widget) {
		labels := map[string]bool{}
		for _, child := range widget.Children() {
			if button, ok := child.(*gui.Button); ok {
				if label, ok := button.Child().(*gui.Label); ok {
					labels[label.Text()] = true
				}
			}
			walk(child)
		}
		all := true
		for _, label := range want {
			all = all && labels[label]
		}
		found = found || all
	}
	walk(mountVoicePopupView(t, view))
	return found
}

func TestPersonVisibleTextHasNoJoinerDots(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			if text, err := strconv.Unquote(literal.Value); err == nil && strings.Contains(text, "·") {
				t.Errorf("%s: %s joins with a dot; use a comma", set.Position(literal.Pos()), literal.Value)
			}
			return true
		})
	}
}

func TestPreferencesCountAndPagesAppearOnlyWhenNeeded(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	view := func(shown, total, saved, offset int) (string, []string) {
		t.Helper()
		page := profile.BrowsePage{Total: total, TotalRecords: saved, Offset: offset, Records: make([]profile.Record, shown)}
		d := &desktop{client: c, profileUI: profileViewState{loaded: true, page: page}}
		return mountedLibraryText(t, d.profileBrowsePager()), mountedButtonLabels(t, d.profileBrowsePager())
	}
	for _, test := range []struct {
		total, saved int
		want         string
	}{{1, 1, "1 item"}, {2, 2, "2 items"}, {2, 5, "2 items, 5 saved in total"}, {0, 3, "0 matches, 3 saved items"}, {0, 0, ""}} {
		text, buttons := view(test.total, test.total, test.saved, 0)
		if text != test.want || len(buttons) != 0 {
			t.Errorf("%d of %d saved: text %q buttons %q, want %q and no pager", test.total, test.saved, text, buttons, test.want)
		}
	}
	for offset, want := range map[int]string{0: "Page 1 of 2", 20: "Page 2 of 2"} {
		text, buttons := view(min(20, 25-offset), 25, 25, offset)
		if !strings.Contains(text, "25 items") || !strings.Contains(text, want) || strings.Join(buttons, ",") != "Previous,Next" {
			t.Errorf("offset %d: text %q buttons %q", offset, text, buttons)
		}
	}
}

func TestPreferenceCardsUseSentenceCaseAndPlainScope(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	records := []profile.Record{{ID: "a", Kind: profile.WritingRule, Text: "Keep it short.", Enabled: true}, {ID: "b", Kind: profile.Fact, Text: "I take oat milk."}}
	d := &desktop{client: c, profileUI: profileViewState{loaded: true, page: profile.BrowsePage{Total: 2, TotalRecords: 2, Records: records}}}
	text := mountedLibraryText(t, d.profileView())
	for _, want := range []string{"Writing rule, active", "Preference, paused", "Applies everywhere"} {
		if !strings.Contains(text, want) {
			t.Errorf("want %q:\n%s", want, text)
		}
	}
}

func TestLibraryEntryCardsStartWithACapital(t *testing.T) {
	d := &desktop{}
	for kind, want := range map[knowledge.Kind]string{knowledge.Person: "Person, confirmed", knowledge.Project: "Project, confirmed", knowledge.Topic: "Topic, confirmed"} {
		text := mountedLibraryText(t, d.knowledgeEntityCard(knowledge.Entity{ID: "manual-x", Name: "Atlas", Kind: kind, State: knowledge.Confirmed}))
		if !strings.Contains(text, want) {
			t.Errorf("want %q:\n%s", want, text)
		}
	}
	inferred := knowledge.Entity{ID: enrich.EntityID(knowledge.Project, "Atlas", "editor.app", ""), Name: "Atlas", Kind: knowledge.Project, State: knowledge.Proposed, Inference: &knowledge.Inference{AppID: "com.example.editor"}}
	if text := mountedLibraryText(t, d.inferredEntityCard(inferred)); !strings.Contains(text, "Project, inferred from ") {
		t.Errorf("inferred card:\n%s", text)
	}
	if text := mountedLibraryText(t, d.librarySubjectGroupCard([]knowledge.Entity{inferred})); !strings.Contains(text, "Project, 1 saved context") || strings.Contains(text, "1 saved contexts") {
		t.Errorf("grouped card:\n%s", text)
	}
}

func TestSavedNoteButtonsShareARow(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	d := &desktop{client: c.WithDeletion(noDeletion{}), tokens: themePalette(false)}
	view := d.memorySourceRow(SearchHit{SourceID: "note", AppID: "sh.blur.notes", Text: "# Stand\nOrder the tablet stand."})
	if !sharedButtonRow(t, view, "Edit note", "Delete from memory") {
		t.Errorf("note buttons are stacked: %q", mountedButtonLabels(t, view))
	}
	if text := mountedLibraryText(t, view); !strings.Contains(text, "Note, Stand") {
		t.Errorf("note heading:\n%s", text)
	}
}

func TestAutomaticLibraryButtonsShareARow(t *testing.T) {
	c, _, _ := todayTaskClient(t)
	c.localAI = &localAIController{settings: LocalAISettings{Enabled: true, Provider: ProviderApple, AutomaticLibrary: true}}
	view := (&desktop{client: c}).librarySettingsView()
	if !sharedButtonRow(t, view, "Retry saved sources", "Pause automatic Library") {
		t.Errorf("Automatic Library buttons are stacked: %q", mountedButtonLabels(t, view))
	}
}

func TestSafariCaptureIsNotOfferedWhereItCannotBeUsed(t *testing.T) {
	if !supportsSafariPageCaptureSetting() || safariPageCaptureBuildConfigured() {
		t.Skip("needs a macOS build without Safari page capture")
	}
	d := &desktop{client: NewClient(&testData{})}
	t.Cleanup(d.client.Close)
	d.capture = ingest.NewController(&startupCaptureSource{state: platform.Available}, func(context.Context) (func(context.Context) error, error) {
		return func(context.Context) error { return nil }, nil
	})
	text := mountedLibraryText(t, d.captureSettingsView())
	if !strings.Contains(text, "Safari page capture is not available in this version of Blur.") || strings.Contains(text, "entitlements") {
		t.Errorf("unavailable Safari capture:\n%s", text)
	}
	if buttons := strings.Join(mountedButtonLabels(t, d.captureSettingsView()), "\n"); strings.Contains(buttons, "Safari") {
		t.Errorf("button that cannot be pressed:\n%s", buttons)
	}
	// Someone who had it on can still turn it off.
	d.preferences.SafariPageCaptureEnabled = true
	if buttons := strings.Join(mountedButtonLabels(t, d.captureSettingsView()), "\n"); !strings.Contains(buttons, "Disable Safari page capture") {
		t.Errorf("no way to turn Safari capture off:\n%s", buttons)
	}
}

func TestEmptyMemorySaysNothingIsSavedYet(t *testing.T) {
	const first = "Nothing saved yet. Notes, voice notes and captures appear here."
	const later = "No saved items on this page. Notes, voice notes, and captured sources appear here."
	view := func(u memoryViewState) string {
		t.Helper()
		u.loaded = true
		d := &desktop{page: "Ask", tokens: themePalette(false), memoryUI: u}
		return mountedLibraryText(t, ui.VBox(d.memoryResultViews()...))
	}
	if text := view(memoryViewState{}); !strings.Contains(text, first) || strings.Contains(text, "on this page") {
		t.Errorf("empty memory:\n%s", text)
	}
	for name, u := range map[string]memoryViewState{
		"later page": {previous: []memoryBrowseCursor{{}}},
		"more pages": {page: memoryBrowsePage{more: true}},
		"indexing":   {page: memoryBrowsePage{pending: true}},
		"old notes":  {page: memoryBrowsePage{notesCatchingUp: true}},
	} {
		if text := view(u); !strings.Contains(text, later) || strings.Contains(text, first) {
			t.Errorf("%s:\n%s", name, text)
		}
	}
}
