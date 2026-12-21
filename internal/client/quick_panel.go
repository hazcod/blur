package client

import (
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/golang-gui/goui/gui"
	"github.com/golang-gui/goui/ui"
	"github.com/hazcod/blur/internal/assistant"
	"github.com/hazcod/blur/internal/chronicle"
	"github.com/hazcod/blur/internal/intent"
	"github.com/hazcod/blur/internal/profile"
	"github.com/hazcod/blur/internal/reminders"
	"github.com/hazcod/blur/internal/tasks"
	"github.com/hazcod/blur/internal/today"
)

func quickPanelShouldDismissAfterFocusChange(visible, focused bool) bool {
	return visible && !focused
}

func quickPanelPointerTransition(visible, armed, inside bool) (nextArmed, dismiss bool) {
	if !visible {
		return false, false
	}
	if inside {
		return true, false
	}
	return false, armed
}

func connectQuickPanelFocusDismissal(connect func(func(bool)), visible func() bool, dismiss func()) bool {
	if connect == nil || visible == nil || dismiss == nil {
		return false
	}
	connect(func(focused bool) {
		if quickPanelShouldDismissAfterFocusChange(visible(), focused) {
			dismiss()
		}
	})
	return true
}

type quickConversationTurn struct {
	// A process-local identity keeps repeated answers distinct through bounded
	// history copies. Assigned only when the turn is selected.
	navigationID          *byte
	generationIssue       string
	coverageLimited       bool
	partialCapture        bool
	excerptOnly           bool
	question              string
	answer                string
	sources               int
	sourceIDs             []string
	sourceDigests         map[string]string
	correctionSubjects    map[string]string
	general               bool
	direct                bool
	sent                  int
	rules                 int
	preferencesOmitted    int
	indexingPending       bool
	plan                  assistant.Plan
	action                bool
	conversation          int
	conversationOmitted   int
	conversationTruncated int
}

// quickHistory converts answered turns into the follow-up context.
func quickHistoryTurns(turns []quickConversationTurn) []assistant.Turn {
	history := make([]assistant.Turn, 0, len(turns))
	for _, turn := range turns {
		if turn.action {
			history = nil
			continue
		}
		history = append(history, assistant.Turn{Question: turn.question, Answer: turn.answer, Plan: turn.plan, General: turn.general, SourceIDs: append([]string(nil), turn.sourceIDs...), SourceDigests: maps.Clone(turn.sourceDigests), CorrectionSubjects: maps.Clone(turn.correctionSubjects)})
	}
	if len(history) > quickModelHistoryLimit {
		history = history[len(history)-quickModelHistoryLimit:]
	}
	return history
}

// History is local UI state; exposing older questions never expands model
// context or replaces the draft being composed.
func (d *desktop) quickVisibleTurns() []int {
	if d == nil || len(d.quickConversation) == 0 || (strings.TrimSpace(d.quickInput) != "" || d.quickUI.historyHidden) && !d.quickUI.historyOpen {
		return nil
	}
	last := len(d.quickConversation) - 1
	if !d.quickUI.historyOpen {
		return []int{last}
	}
	indices := make([]int, 0, len(d.quickConversation))
	for i := last; i >= 0; i-- {
		indices = append(indices, i)
	}
	return indices
}

func (d *desktop) setQuickTypedInput(value string) {
	if d == nil {
		return
	}
	d.quickHistory.resetBrowsing()
	d.setQuickDraftInput(value)
}

func (d *desktop) setQuickDraftInput(value string) {
	if d == nil {
		return
	}
	hadContent := len(d.quickVisibleTurns()) > 0 || quickPanelShowsDraftStatus(d.quickInput, d.status) || d.quickUI.savedFlash
	d.quickInput = value
	d.quickUI.draftRevision++
	d.expandedAnswer = false
	d.status = ""
	d.quickUI.savedFlash = false
	d.quickUI.copied = false
	d.quickUI.copyEpoch++
	d.quickUI.historyOpen = false
	d.quickUI.historyHidden = true
	d.quickUI.selectedTurn = nil
	d.quickUI.expandedTurns = nil
	if d.app != nil {
		if hadContent || len(d.quickVisibleTurns()) > 0 {
			d.resizeQuickPanel(false)
		}
		d.app.RequestUpdate()
	}
}

func (d *desktop) showQuickCurrentAnswer() {
	d.quickHistory.resetBrowsing()
	if d.quickInput != "" {
		return
	}
	d.quickUI.historyOpen = false
	d.quickUI.historyHidden = false
	d.quickUI.selectedTurn = nil
	d.quickUI.expandedTurns = nil
}

func appendQuickAction(turns []quickConversationTurn, input, receipt string) []quickConversationTurn {
	turns = append(turns, quickConversationTurn{question: input, answer: receipt, direct: true, action: true})
	if len(turns) > quickConversationLimit {
		turns = append([]quickConversationTurn(nil), turns[len(turns)-quickConversationLimit:]...)
	}
	return turns
}

func appendQuickConversation(turns []quickConversationTurn, question string, result assistant.Result) []quickConversationTurn {
	answer := result.Answer.Text
	if result.Answer.InsufficientEvidence {
		answer = insufficientEvidenceMessage(result.Answer)
	}
	if len(answer) > quickConversationBytes {
		answer = answer[:quickConversationBytes]
		for !utf8.ValidString(answer) {
			answer = answer[:len(answer)-1]
		}
		answer += "…"
	}
	plan := result.Plan
	if plan.Question == "" {
		plan, _ = assistant.PlanQuestion(question, time.Now(), nil)
	}
	var subjects map[string]string
	for _, item := range result.Sources {
		if item.CorrectionSubjectID != "" && slices.Contains(result.Answer.SourceIDs, item.SourceID) {
			if subjects == nil {
				subjects = make(map[string]string)
			}
			subjects[item.SourceID] = item.CorrectionSubjectID
		}
	}
	turns = append(turns, quickConversationTurn{generationIssue: result.GenerationIssue, coverageLimited: result.CoverageLimited, partialCapture: hasPartialCapture(result.Sources), excerptOnly: result.ExcerptOnly, question: question, answer: answer, sources: len(result.Sources), sourceIDs: append([]string(nil), result.Answer.SourceIDs...), sourceDigests: assistant.EvidenceDigests(result.Sources), correctionSubjects: subjects, general: result.General, direct: result.Direct, sent: result.SentItems, rules: result.AppliedRules, preferencesOmitted: result.PreferencesOmitted, indexingPending: result.IndexingPending, plan: plan, conversation: result.ConversationTurns, conversationOmitted: result.ConversationOmitted, conversationTruncated: result.ConversationTruncated})
	if len(turns) > quickConversationLimit {
		turns = append([]quickConversationTurn(nil), turns[len(turns)-quickConversationLimit:]...)
	}
	return turns
}

func hasPartialCapture(sources []assistant.Evidence) bool {
	for _, source := range sources {
		if source.Partial {
			return true
		}
	}
	return false
}

func insufficientEvidenceMessage(answer assistant.Answer) string {
	if text := strings.TrimSpace(answer.Text); text != "" {
		return text
	}
	return "There isn’t enough matching evidence to answer that."
}

func quickPanelShowsDraftStatus(input, status string) bool {
	return strings.TrimSpace(input) != "" && strings.TrimSpace(status) != ""
}

func quickPanelShowsDayPreview(preview, pinned, expanded, hasDraftStatus bool) bool {
	return preview && !pinned && !expanded && !hasDraftStatus
}

func quickNoteShouldReopenAfterFailure(isQuickNote, failed bool) bool { return isQuickNote && failed }

type quickPanelFocusWindow interface {
	SetFocusedWidget(gui.Widget) bool
}

type quickPanelBackgroundWindow interface {
	SetStyleName(string)
}

func setQuickPanelHostBackground(window quickPanelBackgroundWindow) {
	if window != nil {
		// Styling the panel's content alone leaves the native window's exposed
		// client area in the app theme's gray. Set the host clear/fill too.
		window.SetStyleName("interact-background")
	}
}

func focusQuickPanelComposer(window quickPanelFocusWindow, input gui.Widget) bool {
	return window != nil && input != nil && window.SetFocusedWidget(input)
}

func quickPanelShouldFocusInput(hovered, pinned bool) bool {
	return hovered || pinned
}

func focusQuickPanelInput(hovered, pinned bool, window quickPanelFocusWindow, input gui.Widget) bool {
	return quickPanelShouldFocusInput(hovered, pinned) && focusQuickPanelComposer(window, input)
}

var quickAskPrefixes = []string{"what ", "who ", "when ", "where ", "why ", "how ", "which ", "can ", "could ", "did ", "do ", "does ", "is ", "are ", "was ", "were ", "have ", "has ", "should ", "would ",
	"give me", "show me", "tell me", "summarize", "summarise", "recap", "list", "find", "search", "remind me what", "explain", "describe", "pull up", "look up", "get me", "brief me", "catch me up",
	"translate", "calculate", "compare", "convert", "define", "generate", "write me", "draft me",
	"geef me ", "geef mij ", "vertel me ", "vertel mij ", "toon me ", "toon mij ", "toon mijn ", "laat me zien", "laat mij zien",
	"any ", "anything ", "can you", "could you", "what's", "whats", "who's", "where's", "when's", "how's"}

type quickInputKind uint8

const (
	quickInputNote quickInputKind = iota
	quickInputAsk
	quickInputReminder
	quickInputTask
	quickInputFact
	quickInputRule
)

// classifyQuickInput keeps the quick panel's default note behavior while
// giving explicit prefixes for asks, notes, tasks and actual reminders.
func classifyQuickInput(input string) (quickInputKind, string) {
	text := strings.TrimSpace(input)
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "please ") {
		return classifyQuickInput(strings.TrimSpace(text[7:]))
	}
	if strings.HasPrefix(lower, "can you remind me ") || strings.HasPrefix(lower, "could you remind me ") {
		index := strings.Index(lower, "remind me ")
		body := text[index:]
		kind, value := classifyQuickInput(body)
		if kind == quickInputReminder {
			return kind, value
		}
	}
	switch {
	case strings.HasPrefix(lower, "ask:"):
		return quickInputAsk, strings.TrimSpace(text[len("ask:"):])
	case strings.HasPrefix(lower, "note:"):
		return quickInputNote, strings.TrimSpace(text[len("note:"):])
	case strings.HasPrefix(lower, "task:"):
		return quickInputTask, strings.TrimSpace(text[len("task:"):])
	case strings.HasPrefix(lower, "todo:"):
		return quickInputTask, strings.TrimSpace(text[len("todo:"):])
	case strings.HasPrefix(lower, "to-do:"):
		return quickInputTask, strings.TrimSpace(text[len("to-do:"):])
	case strings.HasPrefix(lower, "reminder:"):
		body := strings.TrimSpace(text[len("reminder:"):])
		if body == "" {
			return quickInputReminder, ""
		}
		return quickInputReminder, "Reminder: " + body
	}
	if body, ok := intent.NoteRequest(text); ok {
		return quickInputNote, body
	}
	if kind, body, ok := profile.ParseExplicit(text); ok {
		if kind == profile.WritingRule {
			return quickInputRule, body
		}
		return quickInputFact, body
	}
	if strings.HasPrefix(lower, "remember that ") {
		return quickInputAsk, text
	}
	if body, ok := quickTaskCreation(text, lower); ok {
		return quickInputTask, body
	}
	// "Vergeet niet om 18:00 ..." names a time, so it is a reminder, read the
	// way "herinner me om 18:00 ..." is.
	if rest, ok := dutchTimedForget(text); ok {
		return quickInputReminder, "herinner me " + rest
	}
	if rest, ok := reminders.DutchRequest(text); ok {
		// Like "remind me what ...", this asks Blur to recall something.
		for _, word := range []string{"wat", "wie", "waar", "wanneer", "waarom", "hoe", "hoeveel", "welk", "welke"} {
			if strings.HasPrefix(strings.ToLower(rest), word+" ") {
				return quickInputAsk, text
			}
		}
		return quickInputReminder, text
	}
	if lower == "remind me" || strings.HasPrefix(lower, "remind me to ") || strings.HasPrefix(lower, "remind me in ") ||
		strings.HasPrefix(lower, "remind me at ") || strings.HasPrefix(lower, "remind me on ") ||
		strings.HasPrefix(lower, "remind me tomorrow") || strings.HasPrefix(lower, "remind me next ") {
		return quickInputReminder, text
	}
	if strings.HasPrefix(lower, "remind me every ") {
		return quickInputReminder, text
	}
	if strings.HasPrefix(lower, "remind me ") {
		rest := strings.TrimSpace(strings.TrimPrefix(lower, "remind me "))
		for _, word := range []string{"what", "who", "where", "when", "why", "how", "which"} {
			if rest == word || strings.HasPrefix(rest, word+" ") {
				return quickInputAsk, text
			}
		}
		return quickInputReminder, text
	}
	if quickPanelQuestionIntent(text) {
		return quickInputAsk, text
	}
	return quickInputNote, text
}

func quickPanelAskText(input string) string {
	kind, text := classifyQuickInput(input)
	if kind != quickInputAsk {
		return strings.TrimSpace(input)
	}
	return text
}

func quickPanelNoteText(input string) string {
	if body, ok := intent.NoteRequest(input); ok {
		return body
	}
	// A forced save makes the entire draft note content. Classification must
	// not rewrite its spacing, line endings, question or reminder wording.
	return input
}

func quickPanelQuestionIntent(input string) bool {
	query := strings.TrimSpace(input)
	if query == "" {
		return false
	}
	if assistant.IsCalculation(query) {
		return true
	}
	if assistant.IsCreationRequest(query) {
		return true
	}
	if assistant.IsDutchReadRequest(query) {
		return true
	}
	query = strings.ToLower(query)
	query = strings.TrimSpace(strings.TrimPrefix(query, "please "))
	// The shared grammar also knows Dutch question words.
	if strings.HasSuffix(query, "?") || intent.QuestionPrefix(query) {
		return true
	}
	for _, prefix := range quickAskPrefixes {
		if !strings.HasPrefix(query, prefix) {
			continue
		}
		rest := query[len(prefix):]
		if strings.HasSuffix(prefix, " ") || rest == "" {
			return true
		}
		if r, _ := utf8.DecodeRuneInString(rest); !unicode.IsLetter(r) && r != '\'' {
			return true
		}
	}
	for _, word := range strings.FieldsFunc(query, func(r rune) bool { return !unicode.IsLetter(r) }) {
		if word == "recap" || word == "summary" {
			return true
		}
	}
	return false
}

func quickPanelWantsAnswer(input string) bool {
	kind, _ := classifyQuickInput(input)
	return kind == quickInputAsk
}

func quickPanelWindowIDs(dashboardOpen, quickMounted bool) []string {
	ids := make([]string, 0, 2)
	if quickMounted {
		ids = append(ids, "quick")
	}
	if dashboardOpen {
		ids = append(ids, "main")
	}
	return ids
}

func (d *desktop) quickWindowView() ui.WindowView {
	title, content := "Blur", d.quickPanel()
	window := ui.Window("quick").Title(title).
		Size(quickPanelWidth, float32(quickPanelCreationHeight())).MinSize(quickPanelWidth, float32(quickPanelCreationHeight())).Center(true).
		Chrome(ui.WindowChromeNone).Transparent(false).Content(transientMount(content, func() {
		_ = resizeDesktopQuickPanel(d.app, float64(quickPanelCreationHeight()))
		if d.quickPanelPinned {
			_ = prepareDesktopTransient(d.app, "quick")
		}
	}))
	window = addDesktopBackgroundClose(window, d.app, "quick", func() {
		d.quickPanelPinned = false
		d.quickPreview = false
		d.quickHoverEpoch++
		d.quickPanelPointerArmed = false
		d.collapseTransientContent("quick")
	})
	return addDesktopQuickShortcut(window, d.app, d.handleQuickPanelEscape,
		ui.Shortcut(ui.KeyEnter).Modifiers(ui.ModCommand).Enabled(strings.TrimSpace(d.quickInput) != "").OnActivate(d.quickEnterWithCommand),
		ui.Shortcut(ui.KeyC).Modifiers(ui.ModCommand).Enabled(d.quickCopyAvailable()).OnActivate(d.copyLatestQuickAnswer),
		ui.Shortcut(ui.KeyS).Modifiers(ui.ModCommand).Enabled(d.quickNoteSaveAvailable()).OnActivate(d.saveQuickSelectionAsNote),
		ui.Shortcut(ui.KeyArrowUp).Enabled(len(d.quickConversation) > 0 || len(d.quickHistory.entries) > 0).OnActivate(func() { d.navigateQuickPanel(-1) }),
		ui.Shortcut(ui.KeyArrowDown).Enabled(len(d.quickConversation) > 0 || d.quickHistory.active).OnActivate(func() { d.navigateQuickPanel(1) }),
		ui.Shortcut(ui.KeyTab).Enabled(d.quickHistory.CanComplete(d.quickInput)).OnActivate(func() {
			if value, ok := d.quickHistory.Complete(d.quickInput); ok {
				d.setQuickHistoryInput(value)
			}
		}),
		ui.Shortcut(ui.KeyEnter).Enabled(strings.TrimSpace(d.quickInput) != "").OnActivate(d.quickEnterPlain),
	)
}

func (d *desktop) watchQuickPanelFocus() {
	if d == nil || d.app == nil || d.quickFocusWatching {
		return
	}
	d.quickFocusWatching = true
	d.app.Post(func() {
		window := d.app.FindWindow("quick")
		if window == nil {
			d.quickFocusWatching = false
			return
		}
		connectQuickPanelFocusDismissal(
			func(handler func(bool)) { window.ConnectFocus(handler) },
			func() bool { return d.quickPreview || d.quickPanelPinned },
			d.dismissQuickPanel,
		)
	})
}

func (d *desktop) setQuickHistoryInput(value string) {
	d.setQuickDraftInput(value)
}

type quickPreviewGroup struct {
	title string
	items []string
}

func (d *desktop) currentQuickPreviewGroups() []quickPreviewGroup {
	date := localToday()
	snapshot := d.today.Snapshot
	if d.today.Date != "" && d.today.Date != date || snapshot.Date != "" && snapshot.Date != date {
		snapshot = today.Snapshot{}
	}
	var recaps []chronicle.Summary
	for _, summary := range d.hourlySummaries {
		if summary.Start.In(time.Local).Format("2006-01-02") == date {
			recaps = append(recaps, summary)
		}
	}
	return quickPreviewGroups(snapshot, recaps)
}

func quickPreviewGroups(snapshot today.Snapshot, summaries []chronicle.Summary) []quickPreviewGroup {
	groups := []quickPreviewGroup{
		{title: "Highlights", items: previewChangeTexts(snapshot.RecentChanges)},
		{title: "To do", items: previewTodoTexts(snapshot.ConfirmedTodos)},
		{title: "Possible", items: previewTodoTexts(snapshot.TodoCandidates)},
		{title: "Open", items: previewLoopTexts(snapshot.OpenLoops)},
		{title: "Follow-up", items: previewQuestionTexts(snapshot.Questions)},
		{title: "Recap", items: quickPreviewRecaps(summaries)},
	}
	for i := range groups {
		if len(groups[i].items) > 2 {
			groups[i].items = groups[i].items[:2]
		}
		maxText := 88
		if groups[i].title == "Recap" {
			maxText = 104
		}
		for j := range groups[i].items {
			groups[i].items[j] = compactPreviewText(groups[i].items[j], maxText)
		}
	}
	return groups
}

func previewChangeTexts(items []today.Change) []string {
	texts := make([]string, 0, min(2, len(items)))
	for _, item := range items {
		text := strings.TrimSpace(item.Text)
		if item.Origin == today.ChangeOriginUser {
			continue
		}
		// The deterministic activity fallback is intentionally not presented as
		// a recap; app names alone are not useful day-level information.
		if strings.HasPrefix(strings.ToLower(text), "active in ") || len(strings.Fields(text)) < 2 {
			continue
		}
		texts = append(texts, text)
		if len(texts) == 2 {
			break
		}
	}
	return texts
}

func previewTodoTexts(items []today.Todo) []string {
	texts := make([]string, 0, len(items))
	for _, item := range items {
		if text := strings.TrimSpace(item.Text); text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

func previewLoopTexts(items []today.OpenLoop) []string {
	texts := make([]string, 0, len(items))
	for _, item := range items {
		if text := strings.TrimSpace(item.Text); text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

func previewQuestionTexts(items []today.Question) []string {
	texts := make([]string, 0, len(items))
	for _, item := range items {
		if !item.Resolved {
			if text := strings.TrimSpace(item.Text); text != "" {
				texts = append(texts, text)
			}
		}
	}
	return texts
}

func quickPreviewHasUsefulContent(snapshot today.Snapshot, summaries []chronicle.Summary) bool {
	return len(previewChangeTexts(snapshot.RecentChanges))+len(snapshot.ConfirmedTodos)+len(snapshot.TodoCandidates)+len(snapshot.OpenLoops)+len(previewQuestionTexts(snapshot.Questions))+len(quickPreviewRecaps(summaries)) > 0
}

func quickPreviewRecaps(items []chronicle.Summary) []string {
	if len(items) == 0 {
		return nil
	}
	ordered := append([]chronicle.Summary(nil), items...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Start.After(ordered[j].Start) })
	result := make([]string, 0, min(2, len(ordered)))
	for _, item := range ordered {
		text := firstRecapSentence(item.Text)
		if text == "" {
			continue
		}
		result = append(result, compactPreviewText(text, 104))
		if len(result) == 2 {
			break
		}
	}
	return result
}

func firstRecapSentence(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	for index, r := range value {
		if r == '.' || r == '?' || r == '!' {
			return strings.TrimSpace(value[:index+len(string(r))])
		}
	}
	return value
}

func compactPreviewText(value string, max int) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) <= max {
		return value
	}
	value = value[:max-3]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value + "…"
}

func (d *desktop) askFromQuickPanel() {
	if d == nil || d.client == nil || !d.client.CanAskMemory() || d.askLoading {
		return
	}
	d.askQuestion = quickPanelAskText(d.quickInput)
	if d.askQuestion == "" {
		d.status = "Add a question after “ask:” and try again."
		return
	}
	d.quickHistory.Record(d.askQuestion)
	d.askMemory()
}

// quickCopyAvailable reports whether Command-C copies the selected answer: only
// with an empty composer, so the text field keeps its own copy.
func (d *desktop) quickCopyAvailable() bool {
	_, ok := d.quickCopyText()
	return ok
}

func (d *desktop) copyLatestQuickAnswer() {
	answer, ok := d.quickCopyText()
	if !ok {
		return
	}
	d.copyQuickAnswer(answer)
}

// carryQuickToAsk moves the latest quick exchange into the Ask page state.
func (d *desktop) carryQuickToAsk() {
	d.clearRecapSources()
	n := len(d.quickConversation)
	if n == 0 {
		return
	}
	turn := d.quickConversation[n-1]
	result := &assistant.Result{Answer: assistant.Answer{Text: turn.answer}, General: turn.general}
	if d.askResult != nil {
		kept := *d.askResult
		result = &kept
	}
	d.page, d.status = "Ask", ""
	d.askQuestion, d.askResult = turn.question, result
	d.askConversation = append([]quickConversationTurn(nil), d.quickConversation...)
	d.expandedSourceID, d.expandedAnswer = "", false
}

// openDashboard continues the latest quick exchange on the Ask page.
func (d *desktop) openDashboard() {
	if d == nil || d.app == nil {
		return
	}
	// Hiding the panel invalidates the ask state, so carry the exchange after.
	result := d.askResult
	d.hideQuickPanel()
	d.askResult = result
	d.carryQuickToAsk()
	d.dashboardOpen = true
	d.quickUI.preferQuick = false
	d.app.RequestUpdate()
}

func (d *desktop) closeDashboard() {
	d.cancelCloudOperation()
	d.dashboardOpen = false
	d.collapseTransientContent("main")
}

// collapseTransientContent clears expanded answers/source text when a window
// is dismissed, while preserving unsaved note and search drafts.
func (d *desktop) collapseTransientContent(windowID string) {
	if d == nil {
		return
	}
	switch windowID {
	case "quick":
		d.quickUI.historyOpen = false
		d.quickUI.historyHidden = true
		d.quickUI.selectedTurn = nil
		d.quickUI.expandedTurns = nil
		d.invalidateAsk()
		d.resizeQuickPanel(false)
	case "main":
		d.invalidateAsk()
		d.clearKnowledgeSuggestions()
		d.expandedSourceID = ""
		d.expandedChronicleID = ""
		d.chronicleSources = nil
		d.chronicleSourcesNext = ""
		d.chronicleSourcesLoading = false
		d.quickNoteExpanded = false
	}
	if d.app != nil {
		d.app.RequestUpdate()
	}
}

func (d *desktop) openQuickPanel() {
	if d == nil || d.app == nil {
		return
	}
	d.app.Sync(func() {
		if d.meetingUI.overlayOpen {
			d.hideMeetingOverlay()
		}
		d.quickHoverEpoch++
		d.quickPreview = false
		d.quickPanelPinned = true
		d.quickUI.preferQuick = true
		d.quickPanelMounted = true
		d.app.RequestUpdate()
		d.app.Post(d.presentQuickPanel)
	})
}

type quickPanelPresentWindow interface {
	Show() error
	SetStyleName(string)
	SetFocusedWidget(gui.Widget) bool
}

func (d *desktop) presentQuickPanel() {
	if d == nil || d.app == nil || !d.quickPanelMounted {
		return
	}
	quick := d.app.FindWindow("quick")
	if quick == nil {
		// Mounting a requested native window is asynchronous; retry after the
		// declarative update has had a turn to complete.
		d.app.TimeoutFunc(25*time.Millisecond, func() {
			if window := d.app.FindWindow("quick"); window != nil {
				d.showQuickPanelWindow(window)
			}
		})
		return
	}
	d.showQuickPanelWindow(quick)
}

func (d *desktop) focusQuickPanelComposerWhenReady(attempt int) {
	if d == nil || d.app == nil || !quickPanelShouldFocusInput(d.quickPreview, d.quickPanelPinned) {
		return
	}
	quick := d.app.FindWindow("quick")
	if quick != nil && focusQuickPanelInput(d.quickPreview, d.quickPanelPinned, quick, d.app.FindWidget("quick", "quick-input")) {
		return
	}
	if attempt >= 3 {
		slog.Debug("quick capture input focus unavailable", "result", "not_focused")
		return
	}
	d.app.TimeoutFunc(25*time.Millisecond, func() {
		d.focusQuickPanelComposerWhenReady(attempt + 1)
	})
}

// watchQuickPanelPointer attaches to GoUI's native pointer-crossing events.
// This stays idle while the pointer is stationary and is scoped to Interact.
func (d *desktop) watchQuickPanelPointer() {
	if d == nil || d.app == nil || (!d.quickPreview && !d.quickPanelPinned) {
		return
	}
	widget := d.app.FindWidget("quick", "quick-panel-root")
	if widget == nil || widget == d.quickPanelPointerWidget && d.quickPanelPointerController != nil {
		return
	}
	if d.quickPanelPointerWidget != nil && d.quickPanelPointerController != nil {
		d.quickPanelPointerWidget.RemoveEventController(d.quickPanelPointerController)
	}
	controller := gui.NewMotionEventController()
	controller.ConnectContainsHover(d.onQuickPanelPointer)
	widget.AddEventController(controller)
	d.quickPanelPointerWidget, d.quickPanelPointerController = widget, controller
	d.quickPanelPointerArmed = desktopQuickPanelPointerInside(d.app)
}

var quickTaskListSuffixes = []string{" to my todo list", " to my to-do list", " to my to do list", " to my task list", " to my tasks", " to my todos", " to my to-dos"}

// A typed "todo" needs no colon. Words that continue a sentence ("to do this we
// need ...") keep the text a note.
var quickTodoPrefix = regexp.MustCompile(`(?i)^(?:todo|to-do|to do)\s+(\S.*)$`)
var quickTodoSentence = regexp.MustCompile(`(?i)^(?:list|lists|item|items|app|this|that|it|so|is|are|was|were)(?:\s|$)`)

// "Put X on my tasks" is left to a selected model, which may read it better;
// without one it must still not be saved as a note.
var quickPutListTask = regexp.MustCompile(`(?i)^(?:please\s+)?put\s+(.+?)\s+on\s+(?:(?:my|the)\s+)?(?:tasks|task list|todo list|to-do list|to do list|todos|to-dos)[.! ]*$`)

var quickDutchListTask = regexp.MustCompile(`(?i)^zet\s+(.+?)\s+op\s+(?:(?:mijn|de|onze)\s+)?(?:takenlijst|(?:todo|to-do|to do)[- ]?lijst)[.! ]*$`)

// "Vergeet niet X" is a task. "Vergeet niet dat ..." states something to keep.
var quickDutchForget = regexp.MustCompile(`(?i)^vergeet\s+niet\s+(?:om\s+)?(.+?)[.! ]*$`)
var quickDutchForgetRest = regexp.MustCompile(`(?i)^vergeet\s+niet\s+(.+?)[.! ]*$`)
var quickDutchClause = regexp.MustCompile(`(?i)^(?:dat|wat|wie|waar|wanneer|waarom|hoe|hoeveel|welke?)\s`)

// dutchTimedForget returns what to be reminded of in "vergeet niet om 18:00
// ...". An "om" before a clock time stays with the time; an "om" that only
// means "to" ("om morgen ...") is dropped. Without a time it is a task, and
// "vergeet niet dat ..." states something to keep.
func dutchTimedForget(text string) (string, bool) {
	match := quickDutchForgetRest.FindStringSubmatch(text)
	if match == nil || quickDutchClause.MatchString(match[1]) || !reminders.DutchTimed(text) {
		return "", false
	}
	rest := match[1]
	if len(rest) > 3 && strings.EqualFold(rest[:3], "om ") {
		if after := strings.TrimSpace(rest[3:]); after != "" && (after[0] < '0' || after[0] > '9') {
			rest = after
		}
	}
	return rest, true
}

// quickTaskCreation recognizes unambiguous task-creation phrasings that do
// not use the short "task:" prefix. The text must be non-empty after trimming;
// it is cut to tasks.MaxTitleBytes at a rune boundary.
func quickTaskCreation(text, lower string) (string, bool) {
	body := ""
	if strings.HasSuffix(strings.TrimSpace(text), "?") || len(lower) != len(text) {
		return "", false // a question is never a creation command
	}
	todo := quickTodoPrefix.FindStringSubmatch(text)
	_, listRead := intent.TaskListRequest(text)
	dutchList := quickDutchListTask.FindStringSubmatch(text)
	forget := quickDutchForget.FindStringSubmatch(text)
	switch {
	case dutchList != nil:
		body = dutchList[1]
	// A timed request is not reduced to an undated task.
	case forget != nil && !quickDutchClause.MatchString(forget[1]) && !reminders.DutchTimed(text):
		body = forget[1]
	case todo != nil && !listRead && !quickTodoSentence.MatchString(todo[1]):
		body = todo[1]
	case strings.HasPrefix(lower, "add a task:"), strings.HasPrefix(lower, "add task:"), strings.HasPrefix(lower, "new task:"):
		body = text[strings.Index(text, ":")+1:]
	case strings.HasPrefix(lower, "add a task "), strings.HasPrefix(lower, "add task "), strings.HasPrefix(lower, "new task "):
		body = text[strings.Index(lower, "task ")+len("task "):]
		if rest := strings.ToLower(strings.TrimSpace(body)); rest == "list" || strings.HasPrefix(rest, "list ") || strings.HasPrefix(rest, "lists ") {
			return "", false
		}
		// "Add a task to book ..." names the action after "to".
		if fields := strings.Fields(strings.ToLower(body)); len(fields) > 1 && fields[0] == "to" && fields[1] != "my" && fields[1] != "the" {
			body = strings.TrimSpace(body)[len("to "):]
		}
	case strings.HasPrefix(lower, "add "):
		sentence := strings.TrimRight(lower, ".! ")
		for _, suffix := range quickTaskListSuffixes {
			if strings.HasSuffix(sentence, suffix) && len(sentence) > len("add ")+len(suffix)-1 {
				body = text[len("add ") : len(sentence)-len(suffix)]
				break
			}
		}
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", false
	}
	if len(body) > tasks.MaxTitleBytes {
		cut := tasks.MaxTitleBytes
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = strings.TrimSpace(body[:cut])
	}
	return body, body != ""
}
