package ui

import (
	"fmt"
	"log"
	"strings"

	"github.com/andreujuanc/prr/internal/ai"
	"github.com/andreujuanc/prr/internal/config"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// ── PR Picker ───────────────────────────────────────────────────────────

// renderPRPicker renders the pull request selection overlay.
//
// Returns (content, ok). ok=false means the modal has nothing meaningful to
// show; the View() dispatch falls through instead of rendering an empty box.
func (m Model) renderPRPicker() (string, bool) {
	width := 64
	var b strings.Builder

	b.WriteString(styleAccentBlueBold.Render("  SELECT PULL REQUEST"))
	b.WriteString("\n")

	if m.prPickerLoading {
		b.WriteString("\n")
		b.WriteString("  " + m.spinner.View() + " " + styleTextSecondary.Render("Fetching open pull requests..."))
		b.WriteString("\n")
		return b.String(), true
	}

	if m.prPickerError != "" {
		b.WriteString("\n")
		b.WriteString("  " + styleAccentRed.Render(m.prPickerError))
		b.WriteString("\n\n")
		b.WriteString(styleTextMuted.Render("  Press q to quit"))
		return b.String(), true
	}

	b.WriteString("\n")

	// Clamp visible items to fit the terminal (header=2, footer=2, border=2)
	maxVisible := max(m.height-8, 5)
	total := len(m.prPickerItems)

	// Compute visible window centered on cursor
	start := 0
	end := total
	if total > maxVisible {
		start = max(m.prPickerCursor-maxVisible/2, 0)
		end = start + maxVisible
		if end > total {
			end = total
			start = end - maxVisible
		}
	}

	if start > 0 {
		b.WriteString(styleTextMuted.Render("  ...") + "\n")
	}

	for i := start; i < end; i++ {
		pr := m.prPickerItems[i]
		isSelected := i == m.prPickerCursor

		num := fmt.Sprintf("#%-4d", pr.Number)
		title := pr.Title
		maxTitle := max(
			// room for #num + author
			width-16, 20)
		titleRunes := []rune(title)
		if len(titleRunes) > maxTitle {
			title = string(titleRunes[:maxTitle-3]) + "..."
		}
		author := pr.Author.Login

		var line string
		if isSelected {
			line = fmt.Sprintf("%s %s %s",
				styleAccentBlueBold.Render(num),
				styleTextPrimary.Bold(true).Render(title),
				styleTextMuted.Render("("+author+")"))
		} else {
			line = fmt.Sprintf("%s %s %s",
				styleTextSecondary.Render(num),
				styleTextSecondary.Render(title),
				styleTextMuted.Render("("+author+")"))
		}
		b.WriteString(SelectableRow(line, width, isSelected) + "\n")
	}

	if end < total {
		b.WriteString(styleTextMuted.Render("  ...") + "\n")
	}

	b.WriteString("\n")
	b.WriteString(styleTextMuted.Render("  Enter select  q quit"))

	return b.String(), true
}

// ── Model Picker ────────────────────────────────────────────────────────

// modelPickerItem represents a selectable model in the picker.
type modelPickerItem struct {
	id       string // model ID (bare, e.g. "gemini-3.1-flash-lite")
	provider string // provider name (e.g. "gemini", "github-copilot")
	label    string // display label (short human-friendly name)
	thinking bool   // whether the model supports thinking
	price    string // formatted price tag (e.g. "$0.15/$0.60 per 1M tok")
	speed    string // speed icon (e.g. "⚡", "●", "◐")

	// Benchmark data (merged from ~/.config/prr/benchmarks/aoi-benchmark-*.json archives)
	hasBenchmark bool
	recallPct    float64 // overall recall %
	latencyMs    int     // scan latency in ms
	costPerScan  float64 // USD per scan
}

// modelRef returns the "provider/model-id" reference string.
func (m modelPickerItem) modelRef() string {
	return m.provider + "/" + m.id
}

// pickerSection groups model items under a heading.
type pickerSection struct {
	title string
	items []modelPickerItem
}

// enrichWithBenchmark loads benchmark data and populates picker items.
func enrichWithBenchmark(items []modelPickerItem) []modelPickerItem {
	bench, err := config.LoadBenchmarkResults("aoi")
	if err != nil || bench == nil {
		return items
	}
	for i := range items {
		if bm := bench.GetModelBenchmark(items[i].id); bm != nil {
			items[i].hasBenchmark = true
			items[i].recallPct = bm.RecallPct
			items[i].latencyMs = bm.LatencyMs
			items[i].costPerScan = bm.CostPerScan
		}
	}
	return items
}

// availableModels returns the review models, filtered to configured providers.
func availableModels(providers []string) []modelPickerItem {
	models := config.ReviewModels(providers...)
	items := make([]modelPickerItem, len(models))
	for i, m := range models {
		items[i] = modelPickerItem{id: m.ID, provider: m.Provider, label: m.Label, thinking: m.Thinking, price: m.PriceTag(), speed: m.SpeedIcon()}
	}
	return items
}

// availableAOIModels returns the AOI-suitable models, filtered to configured providers.
func availableAOIModels(providers []string) []modelPickerItem {
	models := config.AOIModels(providers...)
	items := make([]modelPickerItem, len(models))
	for i, m := range models {
		items[i] = modelPickerItem{id: m.ID, provider: m.Provider, label: m.Label, thinking: m.Thinking, price: m.PriceTag(), speed: m.SpeedIcon()}
	}
	return enrichWithBenchmark(items)
}

// switchModel attempts to switch the AI client to the given model.
// modelRef is "provider/model-id" format. Returns the new model name on success.
// Persists the choice to config.
func (m *Model) switchModel(modelRef string) string {
	switcher, ok := m.aiClient.(ai.ModelSwitcher)
	if !ok {
		return m.aiModelName
	}

	ref, err := config.ParseModelRef(modelRef)
	if err != nil {
		return m.aiModelName
	}

	models, _ := config.LoadModels()
	mcfg := config.GetModelConfig(models, ref.ModelID)

	// Resolve API key for the target provider. Keyless providers
	// (claude-code) don't need a key in config — their CLI handles auth.
	cfg, err := config.Load()
	if err != nil {
		return m.aiModelName
	}
	apiKey := cfg.APIKeyFor(ref.Provider)
	if apiKey == "" && !config.IsKeylessProvider(ref.Provider) {
		m.flashErr = "No API key configured for provider " + ref.Provider
		return m.aiModelName
	}
	pc := cfg.ProviderConfigFor(ref.Provider)

	if err := switcher.SwitchModel(ai.ProviderConfig{
		ProviderName:    ref.Provider,
		ModelID:         ref.ModelID,
		APIKey:          apiKey,
		BaseURL:         pc.BaseURL,
		MaxOutputTokens: mcfg.MaxOutputTokens,
		Temperature:     ai.TempPtr(mcfg.Temperature),
		ThinkingBudget:  mcfg.ThinkingBudget.Review,
	}); err != nil {
		return m.aiModelName
	}

	m.aiModelName = ref.ModelID

	// Persist to config so the choice survives restarts
	cfg.StrongModel = modelRef
	if err := config.Save(cfg); err != nil {
		log.Printf("Warning: failed to persist model selection: %v", err)
		m.flashErr = "Warning: model changed but could not save to config"
	}

	return ref.ModelID
}

// switchAOIModel attempts to switch the AOI client to the given model.
// modelRef is "provider/model-id" format.
func (m *Model) switchAOIModel(modelRef string) string {
	if m.aoiClient == nil {
		return m.aoiModelName
	}

	switcher, ok := m.aoiClient.(ai.ModelSwitcher)
	if !ok {
		return m.aoiModelName
	}

	ref, err := config.ParseModelRef(modelRef)
	if err != nil {
		return m.aoiModelName
	}

	// Load model config for fast-mode tuning
	models, _ := config.LoadModels()
	mcfg := config.GetModelConfig(models, ref.ModelID)

	// Resolve API key for the target provider. Keyless providers
	// (claude-code) don't need a key in config — their CLI handles auth.
	cfg, err := config.Load()
	if err != nil {
		return m.aoiModelName
	}
	apiKey := cfg.APIKeyFor(ref.Provider)
	if apiKey == "" && !config.IsKeylessProvider(ref.Provider) {
		m.flashErr = "No API key configured for provider " + ref.Provider
		return m.aoiModelName
	}
	pc := cfg.ProviderConfigFor(ref.Provider)

	if err := switcher.SwitchModel(ai.ProviderConfig{
		ProviderName:    ref.Provider,
		ModelID:         ref.ModelID,
		APIKey:          apiKey,
		BaseURL:         pc.BaseURL,
		MaxOutputTokens: mcfg.MaxOutputTokens,
		Temperature:     ai.TempPtr(mcfg.Temperature),
		ThinkingBudget:  mcfg.ThinkingBudget.Fast,
	}); err != nil {
		return m.aoiModelName
	}

	m.aoiModelName = ref.ModelID
	m.aoiContextLines = mcfg.ResolvedAOIContextLines()

	// Persist to config
	cfg.FastModel = modelRef
	if err := config.Save(cfg); err != nil {
		log.Printf("Warning: failed to persist AOI model selection: %v", err)
		m.flashErr = "Warning: AOI model changed but could not save to config"
	}

	return ref.ModelID
}

// modelPickerSections returns the combined list of picker sections,
// filtered to only show models from providers the user has configured.
func (m Model) modelPickerSections() []pickerSection {
	// Load config to determine which providers have API keys
	var providers []string
	if cfg, err := config.Load(); err == nil {
		providers = cfg.ConfiguredProviders()
	}

	sections := []pickerSection{
		{title: "STRONG MODEL (review)", items: availableModels(providers)},
	}
	if m.aoiClient != nil {
		sections = append(sections, pickerSection{
			title: "FAST MODEL (discovery/AOI)",
			items: availableAOIModels(providers),
		})
	}
	return sections
}

// modelPickerTotalItems returns the total number of items across all sections.
func modelPickerTotalItems(sections []pickerSection) int {
	n := 0
	for _, s := range sections {
		n += len(s.items)
	}
	return n
}

// modelPickerItemAt resolves a flat cursor index to (section, item-within-section).
func modelPickerItemAt(sections []pickerSection, cursor int) (section int, item int) {
	offset := 0
	for si, s := range sections {
		if cursor < offset+len(s.items) {
			return si, cursor - offset
		}
		offset += len(s.items)
	}
	// Shouldn't happen, clamp to last
	if len(sections) == 0 {
		return 0, 0
	}
	last := sections[len(sections)-1]
	return len(sections) - 1, len(last.items) - 1
}

// renderModelPicker renders the model selection overlay with review + AOI sections.
func (m Model) renderModelPicker() (string, bool) {
	sections := m.modelPickerSections()
	if modelPickerTotalItems(sections) == 0 {
		return "", false
	}

	width := 60
	var b strings.Builder

	globalIdx := 0
	for si, section := range sections {
		if si > 0 {
			b.WriteString("\n")
		}
		b.WriteString(styleAccentBlueBold.Render("  " + section.title))
		b.WriteString("\n\n")

		for _, model := range section.items {
			isSelected := globalIdx == m.modelPickerCursor
			isCurrent := (si == 0 && model.id == m.aiModelName) ||
				(si == 1 && model.id == m.aoiModelName)

			providerTag := styleTextMuted.Render("[" + model.provider + "] ")
			name := model.label
			if isSelected {
				name = styleTextPrimary.Bold(true).Render(name)
			} else {
				name = styleTextSecondary.Render(name)
			}

			suffix := ""
			if model.thinking {
				suffix = styleTextMuted.Render(" [thinking]")
			}
			if isCurrent {
				suffix += styleAccentGreen.Render(" ●")
			}

			// Benchmark or static metadata
			meta := ""
			if model.hasBenchmark {
				meta = styleTextMuted.Render(fmt.Sprintf("  %.0f%% recall  %.1fs  $%.3f/scan",
					model.recallPct, float64(model.latencyMs)/1000, model.costPerScan))
			} else if model.speed != "" || model.price != "" {
				parts := []string{}
				if model.speed != "" {
					parts = append(parts, model.speed)
				}
				if model.price != "" {
					parts = append(parts, model.price)
				}
				meta = styleTextMuted.Render("  " + strings.Join(parts, " "))
			}

			line := fmt.Sprintf("%s%s%s%s", providerTag, name, suffix, meta)
			b.WriteString(SelectableRow(line, width, isSelected) + "\n")
			globalIdx++
		}
	}

	b.WriteString("\n")
	b.WriteString(styleTextMuted.Render("  Enter select  Esc cancel"))

	return b.String(), true
}

// ── Help Modal ──────────────────────────────────────────────────────────

// helpBinding is a help row. keys are the key strings (as tea reports
// them: "j", "ctrl+d", "pgdown") the row covers; key is how it reads.
// A row without keys documents the mouse.
type helpBinding struct {
	key  string
	desc string
	keys []string
}

func hb(key, desc string, keys ...string) helpBinding {
	return helpBinding{key: key, desc: desc, keys: keys}
}

type helpSection struct {
	title    string
	bindings []helpBinding
}

// helpSections lists the keys that work where the user is: the comment
// box, or the focused pane (the AI panel by tab, the diff by view),
// plus the keys every pane has. Keep in step with Update's key
// handling; TestHelp_ListsEveryHandledKey checks it.
func (m Model) helpSections() []helpSection {
	if m.commenting {
		// The comment box takes every other key as text
		return []helpSection{{
			title: "COMMENT",
			bindings: []helpBinding{
				hb("Ctrl+S", "Post the comment", "ctrl+s"),
				hb("Esc", "Cancel (twice to discard a draft)", "esc"),
				hb("Ctrl+O", "Answer a waiting OpenCode prompt", "ctrl+o"),
				hb("F2", "Mouse capture off / on", "f2"),
				hb("F1", "Toggle this help", "f1"),
			},
		}}
	}

	global := helpSection{
		title: "GLOBAL",
		bindings: []helpBinding{
			hb("Tab / S-Tab", "Cycle panes", "tab", "shift+tab"),
			hb("Click", "Focus a pane / pick a file"),
			hb("Wheel", "Scroll the pane under the pointer"),
			hb("F2", "Mouse capture off / on (off: select text)", "f2"),
			hb("Ctrl+A", "Toggle AI panel", "ctrl+a"),
			hb("Ctrl+B", "Toggle file panel", "ctrl+b"),
			hb("Ctrl+S", "Submit PR review to GitHub", "ctrl+s"),
			hb("Ctrl+O", "Answer a waiting OpenCode prompt", "ctrl+o"),
			hb("Esc", "Stop the running AI answer / review", "esc"),
			hb("F1", "Toggle this help (also while typing)", "f1"),
			hb("Ctrl+C", "Quit (stops a running AI answer first)", "ctrl+c"),
		},
	}

	// Keys of the file list and the diff, not the AI panel
	shared := []helpBinding{
		hb("n/p", "Next / prev unreviewed file", "n", "p"),
		hb("a", "AI review (file or PR)", "a"),
		hb("A", "Re-review the PR, no cache (asks first)", "A"),
		hb("m", "Switch model", "m"),
		hb("T", "Switch theme", "T"),
		hb("?", "Toggle this help", "?"),
		hb("q", "Quit (asks while work runs)", "q"),
	}

	sections := []helpSection{global}
	switch m.focusedPane {
	case PaneFileList:
		sections = append(sections, helpSection{
			title: "FILE LIST",
			bindings: append([]helpBinding{
				hb("j/k", "Navigate", "j", "k", "down", "up"),
				hb("PgDn/PgUp", "Page down / up", "pgdown", "pgup"),
				hb("Home/End", "First / last row", "home", "end"),
				hb("Wheel", "Move the cursor"),
				hb("Enter", "Open file in the diff / expand dir", "enter"),
				hb("l/h", "Expand dir, open file / collapse, parent", "l", "h", "right", "left"),
				hb("Space", "Toggle reviewed (dir: expand)", "space"),
				hb("r", "Hide / show reviewed files", "r"),
				hb("o", "Refresh PR from origin", "o"),
			}, shared...),
		})
	case PaneDiff:
		if m.viewMode == viewModeActions {
			sections = append(sections, helpSection{
				title: "ACTIONS",
				bindings: []helpBinding{
					hb("j/k", "Move", "j", "k", "down", "up"),
					hb("Enter", "Expand / collapse a run", "enter"),
					hb("r", "Refresh runs", "r"),
				},
			})
		}
		sections = append(sections, helpSection{
			title: "DIFF",
			bindings: append([]helpBinding{
				hb("j/k", "Move cursor", "j", "k", "down", "up"),
				hb("G/g", "Jump to bottom / top (End / Home)", "G", "g", "end", "home"),
				hb("Ctrl+D/U", "Half-page down / up (also d / u)", "ctrl+d", "ctrl+u", "d", "u"),
				hb("PgDn/PgUp", "Page down / up (also Ctrl+F, f)", "pgdown", "pgup", "ctrl+f", "f"),
				hb("+/-", "More / less context", "+", "=", "-", "_"),
				hb("Space", "Toggle reviewed status", "space"),
				hb("] / [", "Next / prev hunk", "]", "["),
				hb("} / {", "Next / prev finding", "}", "{"),
				hb("c", "Comment on line", "c"),
				hb("F", "Toggle inline findings", "F"),
				hb("b", "Toggle git blame", "b"),
				hb("Esc", "Back to the AI panel (after a jump)", "esc"),
			}, shared...),
		})
	case PaneChat:
		panel := helpSection{
			title: "AI PANEL",
			bindings: []helpBinding{
				hb("] / [", "Next / prev tab", "]", "["),
				hb("PgDn/PgUp", "Scroll", "pgdown", "pgup"),
			},
		}
		if m.aiPanelTab != tabChat {
			// On the Chat tab "?" is typed into the message
			panel.bindings = append(panel.bindings, hb("?", "Toggle this help", "?"))
		}
		sections = append(sections, panel)
		switch m.aiPanelTab {
		case tabReview:
			sections = append(sections, helpSection{
				title: "REVIEW TAB",
				bindings: []helpBinding{
					hb("j/k", "Navigate findings", "j", "k", "down", "up"),
					hb("l/h", "Expand / collapse finding", "l", "h", "right", "left"),
					hb("Enter", "Jump to finding in the diff", "enter"),
					hb("Space", "Toggle finding resolved", "space"),
					hb("c", "Post finding as line comment", "c"),
					hb("C", "Submit all findings as a GitHub review", "C"),
					hb("g", "Post finding as PR comment", "g"),
					hb("f", "Fix with OpenCode", "f"),
					hb("|", "Pipe finding to the first target", "|"),
					hb("x", "Action menu (all publish / pipe options)", "x"),
				},
			})
		case tabTasks:
			sections = append(sections, helpSection{
				title: "TASKS TAB",
				bindings: []helpBinding{
					hb("j/k", "Navigate tasks", "j", "k", "down", "up"),
					hb("Enter", "Show output in the diff (Esc returns)", "enter"),
					hb("d", "Cancel running task (asks first)", "d"),
					hb("x", "Remove finished task", "x"),
				},
			})
		case tabChat:
			sections = append(sections, helpSection{
				title: "CHAT TAB",
				bindings: []helpBinding{
					hb("Enter", "Send message", "enter"),
					hb("Ctrl+K", "Clear chat (press twice)", "ctrl+k"),
					hb("] / [", "Next / prev tab (while the input is empty)", "]", "["),
				},
			})
		}
	}
	return sections
}

// Rows of the help and error modals that don't scroll: the title
// (and the blank after the error's), and the blank + hint at the end.
const (
	helpFixedRows  = 3
	errorFixedRows = 4
)

// modalBodyRows is how many scrolling rows a centered modal with fixed
// rows shows: the screen less its border and the fixed rows.
func (m Model) modalBodyRows(fixed int) int {
	return max(m.height-2-fixed, 1)
}

// scrollOffset returns cur moved by delta, kept within the rows past
// the window (total rows, window shown).
func scrollOffset(cur, delta, total, window int) int {
	return max(min(cur+delta, total-window), 0)
}

// helpBodyLines renders the help modal's scrolling rows.
func (m Model) helpBodyLines() []string {
	maxWidth := max(m.width-8, 40)
	if maxWidth > 60 {
		maxWidth = 60
	}
	var lines []string
	for _, section := range m.helpSections() {
		lines = append(lines, "", styleAccentYellowBold.Render("  "+section.title))
		for _, bind := range section.bindings {
			key := footerKeyStyle.Render(fmt.Sprintf("  %-14s", bind.key))
			desc := styleTextSecondary.Render(bind.desc)
			lines = append(lines, truncateToWidth(key+"  "+desc, maxWidth))
		}
	}
	return lines
}

// scrollHelp returns the help modal's offset moved by delta rows.
func (m Model) scrollHelp(delta int) int {
	return scrollOffset(m.helpScroll, delta, len(m.helpBodyLines()), m.modalBodyRows(helpFixedRows))
}

// scrollWindow returns the rows of body shown from offset in a window
// of the given height, and a hint suffix saying where it is when body
// doesn't fit.
func scrollWindow(body []string, offset, height int) ([]string, string) {
	if len(body) <= height {
		return body, ""
	}
	offset = scrollOffset(offset, 0, len(body), height)
	end := offset + height
	return body[offset:end], fmt.Sprintf("  ·  j/k PgUp/PgDn scroll (%d-%d of %d)", offset+1, end, len(body))
}

// renderHelpModal renders the full-screen help overlay.
func (m Model) renderHelpModal() (string, bool) {
	body := m.helpBodyLines()
	if len(body) == 0 {
		return "", false
	}
	shown, where := scrollWindow(body, m.helpScroll, m.modalBodyRows(helpFixedRows))

	var b strings.Builder
	b.WriteString(styleAccentBlueBold.Render("  KEYBOARD SHORTCUTS"))
	b.WriteString("\n")
	b.WriteString(strings.Join(shown, "\n"))
	b.WriteString("\n\n")
	b.WriteString(styleTextMuted.Render("  ? / F1 / Esc close" + where))

	return b.String(), true
}

// ── Error Modal ─────────────────────────────────────────────────────────

// errorBodyLines renders the error modal's scrolling rows: the message
// wrapped to the modal's width, so each row is one screen row.
func (m Model) errorBodyLines() []string {
	width := max(min(m.width-12, 100), 20)
	var lines []string
	for line := range strings.SplitSeq(ansi.Strip(m.errorMsg), "\n") {
		for row := range strings.SplitSeq(ansi.Wrap(line, width, ""), "\n") {
			lines = append(lines, styleTextPrimary.Render("  "+row))
		}
	}
	return lines
}

// scrollError returns the error modal's offset moved by delta rows.
func (m Model) scrollError(delta int) int {
	return scrollOffset(m.errorScroll, delta, len(m.errorBodyLines()), m.modalBodyRows(errorFixedRows))
}

// renderErrorModal renders an error message as a dismissable overlay.
func (m Model) renderErrorModal() (string, bool) {
	if strings.TrimSpace(m.errorMsg) == "" {
		return "", false
	}
	shown, where := scrollWindow(m.errorBodyLines(), m.errorScroll, m.modalBodyRows(errorFixedRows))
	var b strings.Builder
	b.WriteString(styleAccentRed.Bold(true).Render("  ERROR"))
	b.WriteString("\n\n")
	b.WriteString(strings.Join(shown, "\n"))
	b.WriteString("\n\n")
	b.WriteString(styleTextMuted.Render("  Esc / Enter / q dismiss" + where))
	return b.String(), true
}

// ── Submit Review Modal ─────────────────────────────────────────────────

// renderSubmitReviewModal renders the review submission confirmation overlay.
//
// Returns (content, ok). ok=false when there is no review payload at all
// (no Structured review and no deep findings to fall back to) — the
// View() dispatch then falls through instead of rendering an empty box.
//
// When Structured is nil but deep findings exist, a synthetic structured
// review is constructed on the fly so the modal still has meaningful
// verdict + summary content.
func (m Model) renderSubmitReviewModal() (string, bool) {
	if m.reviewState == nil || m.reviewState.Review == nil {
		return "", false
	}
	structured := m.reviewState.Review.Structured
	if structured == nil {
		deep := m.reviewState.GetDeepFindings()
		if len(deep) == 0 {
			return "", false
		}
		structured = buildSyntheticReviewFromDeepFindings(deep)
	}

	verdictLabel, verdictStyle := formatVerdict(structured.Verdict)

	width := 50
	var b strings.Builder

	b.WriteString(styleAccentBlueBold.Render("  SUBMIT REVIEW TO GITHUB"))
	b.WriteString("\n\n")

	b.WriteString("  Verdict: ")
	b.WriteString(verdictStyle.Render(verdictLabel))
	b.WriteString("\n\n")

	summary := structured.Summary
	if summary == "" {
		// Synthetic fallback (deep-only path) has no top-level summary;
		// synthesize one from the finding count so the modal stays useful.
		if n := len(structured.Findings); n > 0 {
			summary = fmt.Sprintf("Submitting %d finding(s) from deep review.", n)
		}
	}
	if len(summary) > 200 {
		summary = summary[:197] + "..."
	}
	if summary != "" {
		b.WriteString(wrapStyled(styleTextSecondary, "  "+summary, width-4))
		b.WriteString("\n\n")
	}

	b.WriteString(styleTextMuted.Render("  This will submit a formal review on the PR."))
	b.WriteString("\n\n")

	for i, opt := range []string{"Submit", "Cancel"} {
		isSelected := i == m.submitReviewCursor
		label := opt
		if isSelected {
			label = styleTextPrimary.Bold(true).Render(label)
		} else {
			label = styleTextSecondary.Render(label)
		}
		b.WriteString(SelectableRow(label, width, isSelected) + "\n")
	}

	return b.String(), true
}

// ── Theme Picker ────────────────────────────────────────────────────────

// renderThemePicker renders the theme selection overlay with a color swatch preview.
func (m Model) renderThemePicker() (string, bool) {
	themes := BuiltinThemes()
	if len(themes) == 0 {
		return "", false
	}

	width := 52
	var b strings.Builder

	b.WriteString(styleAccentBlueBold.Render("  SELECT THEME"))
	b.WriteString("\n\n")

	for i, theme := range themes {
		isSelected := i == m.themePickerCursor
		isCurrent := theme.ID == m.themeBeforePicker

		name := theme.Name
		if isSelected {
			name = styleTextPrimary.Bold(true).Render(name)
		} else {
			name = styleTextSecondary.Render(name)
		}

		// Color swatch: show theme accent colors as colored blocks
		swatch := lipgloss.NewStyle().Foreground(theme.AccentBlue).Render("\u2588") +
			lipgloss.NewStyle().Foreground(theme.AccentGreen).Render("\u2588") +
			lipgloss.NewStyle().Foreground(theme.AccentRed).Render("\u2588") +
			lipgloss.NewStyle().Foreground(theme.AccentYellow).Render("\u2588") +
			lipgloss.NewStyle().Foreground(theme.AccentMauve).Render("\u2588") +
			lipgloss.NewStyle().Foreground(theme.AccentPeach).Render("\u2588")

		suffix := ""
		if isCurrent {
			suffix = styleAccentGreen.Render(" *")
		}

		line := fmt.Sprintf("%s  %s%s", swatch, name, suffix)
		b.WriteString(SelectableRow(line, width, isSelected) + "\n")
	}

	b.WriteString("\n")
	b.WriteString(styleTextMuted.Render("  j/k preview  Enter apply  Esc cancel"))

	return b.String(), true
}

// floatOverlay composites a small floating panel on top of the base view,
// positioned in the top-right area. Unlike centerOverlay, the base content
// remains visible so the user can preview theme changes in real time.
func floatOverlay(base, content string, screenWidth, screenHeight int) string {
	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderFocus).
		Padding(0, 1)

	box := boxStyle.Render(content)
	boxLines := strings.Split(box, "\n")

	// Measure box width from rendered output
	boxW := 0
	for _, l := range boxLines {
		if w := ansi.StringWidth(l); w > boxW {
			boxW = w
		}
	}

	baseLines := strings.Split(base, "\n")
	// Pad base to fill screen height if needed
	for len(baseLines) < screenHeight {
		baseLines = append(baseLines, "")
	}

	// Position: top-right with a small margin
	startRow := 2
	startCol := max(screenWidth-boxW-2, 0)

	// Composite box lines onto base
	for i, bline := range boxLines {
		row := startRow + i
		if row >= len(baseLines) {
			break
		}
		baseLine := baseLines[row]
		baseW := ansi.StringWidth(baseLine)

		// Build: left portion of base + box line
		var composed string
		if startCol <= baseW {
			composed = ansi.Truncate(baseLine, startCol, "") + bline
		} else {
			composed = baseLine +
				strings.Repeat(" ", startCol-baseW) + bline
		}
		baseLines[row] = composed
	}

	// Trim to screen height
	if len(baseLines) > screenHeight {
		baseLines = baseLines[:screenHeight]
	}

	return strings.Join(baseLines, "\n")
}

// centerOverlay draws content in a bordered box centered on the screen.
// A box taller than the screen is cut to fit, keeping its bottom
// border; modals with long content scroll it (scrollWindow) instead.
func centerOverlay(content string, screenWidth, screenHeight int) string {
	lines := strings.Split(content, "\n")

	// Compute content dimensions
	maxW := 0
	for _, l := range lines {
		w := ansi.StringWidth(l)
		if w > maxW {
			maxW = w
		}
	}

	// Add padding/border
	boxWidth := min(maxW+4, screenWidth-4)

	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderFocus).
		Padding(0, 1).
		Width(boxWidth)

	box := boxStyle.Render(content)
	boxLines := strings.Split(box, "\n")
	if screenHeight > 1 && len(boxLines) > screenHeight {
		boxLines = append(boxLines[:screenHeight-1], boxLines[len(boxLines)-1])
	}

	// Vertical centering
	topPad := max((screenHeight-len(boxLines))/2, 0)

	out := make([]string, 0, topPad+len(boxLines))
	// Pad top
	for i := 0; i < topPad; i++ {
		out = append(out, strings.Repeat(" ", screenWidth))
	}
	// Center horizontally
	for _, line := range boxLines {
		w := ansi.StringWidth(line)
		leftPad := max((screenWidth-w)/2, 0)
		out = append(out, strings.Repeat(" ", leftPad)+line)
	}

	return strings.Join(out, "\n")
}
