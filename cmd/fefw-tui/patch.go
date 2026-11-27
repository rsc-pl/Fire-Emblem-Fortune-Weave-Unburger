package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"fefw/internal/importer"
)

// resetPatchOutput selects the default output directory for the current
// edition when the user has not typed a custom path.
func (m *Model) resetPatchOutput() {
	if !m.patchAutoOut && strings.TrimSpace(m.patchOutput.Value()) != "" {
		return
	}
	m.patchOutput.SetValue(importer.DefaultPatchOutputDir(importer.DefaultConfig(), m.patchEdition))
}

func (m *Model) openPatchSetup() tea.Cmd {
	if m.opRunning {
		return nil
	}
	m.screen = screenPatchSetup
	m.patchEditing = false
	m.patchOutput.Blur()
	m.resetPatchOutput()
	m.refreshPatchPreflight()
	m.notice = ""
	return nil
}

func (m *Model) patchOptions() importer.PatchOptions {
	return importer.PatchOptions{
		Config:        defaultConfig(m.root),
		Edition:       m.patchEdition,
		OutputDir:     strings.TrimSpace(m.patchOutput.Value()),
		Layout:        importer.PatchLayoutLayeredFS,
		BuildVersion:  importer.DefaultPatchVersion,
		TargetVersion: "UNKNOWN",
		NoUndub:       !m.patchUndub,
		BuildFPS:      m.patchFPS,
		SkipTitleLogo: !m.patchTitleLogo,
	}
}

func (m *Model) refreshPatchPreflight() {
	m.patchConfirm = false
	m.patchPre = nil
	m.patchPreErr = ""
	opt := m.patchOptions()
	if opt.OutputDir == "" {
		m.patchPreErr = "an output directory is required"
		return
	}
	pre, err := importer.PatchPreflight(opt)
	if err != nil {
		m.patchPreErr = err.Error()
		return
	}
	m.patchPre = pre
}

func (m *Model) togglePatchEdition() {
	if m.patchEdition == importer.EditionHonorifics {
		m.patchEdition = importer.EditionNoHonorifics
	} else {
		m.patchEdition = importer.EditionHonorifics
	}
	if m.patchAutoOut {
		m.patchOutput.SetValue(importer.DefaultPatchOutputDir(importer.DefaultConfig(), m.patchEdition))
	}
	m.refreshPatchPreflight()
}

func (m *Model) handlePatchSetupKey(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if m.patchConfirm {
		switch key {
		case "enter":
			return m.startPatch(true)
		case "esc":
			m.patchConfirm = false
			m.notice = ""
			m.refreshPatchPreflight()
		}
		return nil
	}
	if m.patchEditing {
		switch key {
		case "esc":
			m.patchEditing = false
			m.patchOutput.SetValue(m.patchOutputBefore)
			m.patchOutput.Blur()
			m.refreshPatchPreflight()
			return nil
		case "enter":
			m.patchEditing = false
			m.patchAutoOut = false
			m.patchOutput.Blur()
			m.refreshPatchPreflight()
			return nil
		}
		var cmd tea.Cmd
		m.patchOutput, cmd = m.patchOutput.Update(msg)
		if strings.TrimSpace(m.patchOutput.Value()) != importer.DefaultPatchOutputDir(importer.DefaultConfig(), m.patchEdition) {
			m.patchAutoOut = false
		}
		return cmd
	}

	switch key {
	case "esc":
		m.screen = screenDashboard
	case "q":
		return m.quit()
	case "e", "tab", "left", "right":
		m.togglePatchEdition()
	case "u":
		m.patchUndub = !m.patchUndub
		m.refreshPatchPreflight()
		if m.patchUndub {
			m.notice = "undub voice patch enabled (default)"
		} else {
			m.notice = "undub voice patch disabled for the next build"
		}
	case "f":
		m.patchFPS = !m.patchFPS
		if m.patchFPS {
			m.notice = "60 FPS artifact enabled for the next build (separate deliverable)"
		} else {
			m.notice = "60 FPS artifact disabled (default)"
		}
	case "t":
		m.patchTitleLogo = !m.patchTitleLogo
		m.refreshPatchPreflight()
		if m.patchTitleLogo {
			m.notice = "title-screen plate import enabled (used when the PNG is present)"
		} else {
			m.notice = "title-screen plate import disabled for the next build"
		}
	case "o":
		m.patchOutputBefore = m.patchOutput.Value()
		m.patchEditing = true
		m.patchOutput.Focus()
		return textinput.Blink
	case "r":
		m.refreshPatchPreflight()
		m.notice = "patch preflight refreshed"
	case "enter":
		return m.startPatch(false)
	case "?":
		m.openHelp()
	}
	return nil
}

func (m *Model) patchSetupView() string {
	w, h := m.width, m.height
	if h <= 1 {
		return fitView(m.headerLine(), w, h)
	}

	lines := []string{
		"",
		m.st.Title.Render("BUILD PATCH") + "  " + m.badge("SETUP"),
		m.st.Muted.Render("Compose the installed corpus into an installable RomFS overlay."),
		"",
	}
	lines = append(lines, m.section("edition", w))
	lines = append(lines, m.patchEditionLine())
	lines = append(lines, "")

	lines = append(lines, m.section("inputs", w))
	lines = append(lines, m.patchInputsLines()...)
	lines = append(lines, "  "+m.patchUndubLine())
	lines = append(lines, "  "+m.patchFPSLine())
	lines = append(lines, "  "+m.patchTitleLogoLine())
	lines = append(lines, "")

	lines = append(lines, m.section("output", w))
	lines = append(lines, "  "+m.patchOutput.View())
	lines = append(lines, m.patchOutputLines()...)
	if m.patchConfirm {
		lines = append(lines, "", "  "+m.badge("WARN")+" "+m.st.Warning.Render(
			"Existing patch output will be replaced. Press enter again to confirm, or esc to cancel."))
	}
	lines = append(lines, "")

	lines = append(lines, m.section("preflight", w))
	lines = append(lines, m.patchPreflightLines()...)

	body := fitView(strings.Join(lines, "\n"), w, maxInt(0, h-2))
	return m.headerLine() + "\n" + body + "\n" + m.footerLine(m.patchSetupHints())
}

func (m *Model) patchEditionLine() string {
	canonical := "Canonical / Honorifics"
	noHon := "No-Honorifics"
	if m.patchEdition == importer.EditionHonorifics {
		canonical = m.st.Accent.Render("▸ " + canonical)
	} else {
		noHon = m.st.Accent.Render("▸ " + noHon)
	}
	return "  " + canonical + m.st.Muted.Render("  |  ") + noHon +
		m.st.Muted.Render("    e/tab to switch")
}

func (m *Model) patchUndubLine() string {
	state := "INCLUDED (default)"
	detail := "Japanese romfs voice table + version-locked exefs patch"
	if !m.patchUndub {
		state = "EXCLUDED"
		detail = "text-only build; no exefs or romfs voice delivery"
	}
	return m.st.Label.Render(padRight("undub", 10)) + " " + m.st.Value.Render(state) +
		m.st.Muted.Render(" · "+detail+" · u toggles")
}

func (m *Model) patchFPSLine() string {
	state := "OFF (opt-in)"
	detail := "no FPS record is emitted by default"
	if m.patchFPS {
		state = "ON"
		detail = "separate 60 Hz IPS + FPS archive in .local/dist; install only at 60 Hz"
	}
	return m.st.Label.Render(padRight("fps 60", 10)) + " " + m.st.Value.Render(state) +
		m.st.Muted.Render(" · "+detail+" · f toggles")
}

func (m *Model) patchTitleLogoLine() string {
	state := "AUTO"
	detail := "no plate found; the shipped logo is kept"
	if m.patchPre != nil && m.patchPre.TitleLogo.Present {
		state = "IMPORT"
		detail = fmt.Sprintf("%dx%d · %s", m.patchPre.TitleLogo.Width, m.patchPre.TitleLogo.Height,
			shortDigest(m.patchPre.TitleLogo.SHA256))
		if m.patchPre.TitleLogo.Error != "" {
			state = "FAIL"
			detail = "invalid plate: " + m.patchPre.TitleLogo.Error
		}
	}
	if !m.patchTitleLogo {
		state = "OFF"
		detail = "present plate ignored for the next build"
	}
	return m.st.Label.Render(padRight("title logo", 10)) + " " + m.st.Value.Render(state) +
		m.st.Muted.Render(" · "+detail+" · t toggles")
}

// shortDigest renders a leading digest fragment for a compact status line.
func shortDigest(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func (m *Model) patchInputsLines() []string {
	cfg := defaultConfig(m.root)
	var lines []string
	sourceStatus := "STAGED"
	if !m.source {
		sourceStatus = "NOT STAGED"
	}
	lines = append(lines, m.metric("source", sourceStatus+" · "+cfg.SourceRoot, maxInt(20, m.width-2)))
	if m.sourceErr != "" {
		lines = append(lines, "  "+m.st.Warning.Render(m.sourceErr))
	}
	ledgerStatus := "PRESENT"
	if m.patchPre != nil && !m.patchPre.LedgerPresent {
		ledgerStatus = "MISSING"
	}
	lines = append(lines, m.metric("ledger", ledgerStatus+" · "+cfg.EvidenceDir, maxInt(20, m.width-2)))
	target := "UNKNOWN"
	program := "UNKNOWN"
	programStatus := "UNKNOWN"
	if m.patchPre != nil {
		target = m.patchPre.TargetVersion
		if m.patchPre.ProgramID != "" {
			program = m.patchPre.ProgramID
		}
		programStatus = m.patchPre.ProgramIDStatus
	}
	lines = append(lines, m.metric("target", target+" · program id candidate "+program+" ("+programStatus+")", maxInt(20, m.width-2)))
	return lines
}

func (m *Model) patchOutputLines() []string {
	var lines []string
	if m.patchEditing {
		lines = append(lines, "  "+m.st.Muted.Render("enter accepts · esc restores the previous path"))
	} else {
		lines = append(lines, "  "+m.st.Muted.Render("o edits the output path · enter builds · esc returns"))
	}
	if m.patchPre != nil {
		state := "absent"
		if m.patchPre.OutputExists {
			state = fmt.Sprintf("%s file(s)", comma(m.patchPre.OutputFiles))
		}
		owned := "new output directory"
		if m.patchPre.OutputExists {
			if m.patchPre.OutputOwned {
				owned = "owned by a previous patch build"
			} else {
				owned = "NOT owned; the build will refuse to overwrite it"
			}
		}
		lines = append(lines, "  "+m.st.Muted.Render("state "+state+" · "+owned))
		if m.patchPre.ModRoot != "" {
			lines = append(lines, "  "+m.st.Muted.Render("mod "+m.patchPre.ModRoot+"/romfs/Msg/USen"))
		}
		if m.patchPre.DistDir != "" {
			lines = append(lines, "  "+m.st.Muted.Render("dist "+m.patchPre.DistDir+" (all final artifacts)"))
		}
		if m.patchPre.ZipPath != "" {
			zipState := "new archive"
			if m.patchPre.ZipExists {
				zipState = "will be replaced"
			}
			lines = append(lines, "  "+m.st.Muted.Render("zip "+m.patchPre.ZipPath+" · "+zipState))
		}
	}
	if m.patchEdition == importer.EditionNoHonorifics {
		overlay := "translations/variants/no-honorifics.json"
		overrides := 0
		if m.patchPre != nil {
			overrides = m.patchPre.OverlayOverrides
		}
		lines = append(lines, "  "+m.st.Muted.Render(fmt.Sprintf("overlay %s · %s override(s)", overlay, comma(overrides))))
	}
	return lines
}

func (m *Model) patchPreflightLines() []string {
	var lines []string
	if m.patchPreErr != "" {
		return append(lines, "  "+m.badge("FAIL")+" "+m.st.Failure.Render(m.patchPreErr))
	}
	if m.patchPre == nil {
		return append(lines, "  "+m.st.Muted.Render("preflight has not run"))
	}
	pre := m.patchPre
	if pre.SourceError != "" {
		lines = append(lines, "  "+m.badge("FAIL")+" "+m.st.Failure.Render(pre.SourceError))
	} else {
		lines = append(lines, "  "+m.badge("PASS")+" "+m.st.Value.Render("private JPja/USen source is staged"))
	}
	if pre.LedgerPresent {
		lines = append(lines, "  "+m.badge("PASS")+" "+m.st.Value.Render("source hash ledger is present"))
	} else {
		lines = append(lines, "  "+m.badge("WARN")+" "+m.st.Warning.Render("source hash ledger is missing; the full build will refuse this source"))
	}
	if pre.OutputOwned {
		lines = append(lines, "  "+m.badge("PASS")+" "+m.st.Value.Render("output directory is safe to write"))
	} else {
		lines = append(lines, "  "+m.badge("FAIL")+" "+m.st.Failure.Render("output directory contains files not owned by a previous patch build"))
	}
	lines = append(lines, "  "+m.st.Muted.Render(fmt.Sprintf("corpus %s files · %s records · %s real_en",
		comma(pre.ManifestFiles), comma(pre.ManifestRecords), comma(pre.ManifestRealEN))))
	lines = append(lines, "  "+m.st.Muted.Render("BUILD revalidates edited shards and atomically refreshes translations/manifest.json before composing."))
	if m.patchEdition == importer.EditionNoHonorifics {
		if pre.OverlayPresent {
			lines = append(lines, "  "+m.badge("PASS")+" "+m.st.Value.Render(fmt.Sprintf(
				"no-honorifics overlay loaded · %s override(s)", comma(pre.OverlayOverrides))))
		} else {
			lines = append(lines, "  "+m.badge("FAIL")+" "+m.st.Failure.Render("no-honorifics overlay is not available"))
		}
	}
	switch {
	case !pre.TitleLogo.Present:
		lines = append(lines, "  "+m.badge("INFO")+" "+m.st.Muted.Render(
			"no title-screen plate at "+pre.TitleLogo.Path+"; the shipped logo is kept"))
	case pre.TitleLogo.Error != "":
		lines = append(lines, "  "+m.badge("FAIL")+" "+m.st.Failure.Render(truncateANSI(
			"title-screen plate rejected: "+pre.TitleLogo.Error, maxInt(12, m.width-10))))
	default:
		lines = append(lines, "  "+m.badge("PASS")+" "+m.st.Value.Render(fmt.Sprintf(
			"title-screen plate ready · %dx%d · %s", pre.TitleLogo.Width, pre.TitleLogo.Height,
			shortDigest(pre.TitleLogo.SHA256))))
	}
	for _, e := range pre.Errors {
		lines = append(lines, "  "+m.badge("FAIL")+" "+m.st.Failure.Render(truncateANSI(e, maxInt(12, m.width-10))))
	}
	for _, w := range pre.Warnings {
		lines = append(lines, "  "+m.badge("WARN")+" "+m.st.Warning.Render(truncateANSI(w, maxInt(12, m.width-10))))
	}
	if pre.HasBlockingError() {
		lines = append(lines, "", "  "+m.st.Failure.Render("Resolve the blocking preflight findings before building."))
	}
	return lines
}

func (m *Model) patchSetupHints() string {
	if m.patchConfirm {
		return m.hintLine(
			m.hint("enter", "confirm replace"),
			m.hint("esc", "cancel"),
		)
	}
	if m.patchEditing {
		return m.hintLine(
			m.hint("enter", "accept path"),
			m.hint("esc", "restore"),
		)
	}
	return m.hintLine(
		m.hint("e", "edition"),
		m.hint("u", "undub"),
		m.hint("f", "60 FPS"),
		m.hint("t", "title logo"),
		m.hint("o", "output"),
		m.hint("r", "refresh"),
		m.hint("enter", "build"),
		m.hint("esc", "back"),
		m.hint("?", "help"),
	)
}

func (m *Model) startPatch(confirmed bool) tea.Cmd {
	if m.opRunning {
		return nil
	}
	opt := m.patchOptions()
	pre, err := importer.PatchPreflight(opt)
	if err != nil {
		m.patchPreErr = err.Error()
		m.notice = "patch preflight: " + err.Error()
		return nil
	}
	m.patchPre = pre
	m.patchPreErr = ""
	if pre.HasBlockingError() {
		m.notice = "patch preflight has blocking findings"
		return nil
	}
	if !confirmed && ((pre.OutputExists && pre.OutputFiles > 0) || pre.ZipExists) {
		m.patchConfirm = true
		m.notice = "existing patch output; press enter again to replace it"
		return nil
	}
	m.patchConfirm = false

	ctx, cancel := context.WithCancel(context.Background())
	m.opToken++
	token := m.opToken
	ch := make(chan opEvent, 64)
	m.events = ch
	m.cancel = contextCancel(cancel)
	m.opKind = opPatch
	m.opRunning = true
	m.opStarted = time.Now()
	m.patchRes = nil
	m.patchErr = nil
	m.patchProg = importer.PatchProgress{Stage: "preflight", Detail: "starting"}
	m.notice = ""
	m.screen = screenOperation

	go func() {
		res, buildErr := importer.BuildPatch(ctx, opt, func(p importer.PatchProgress) {
			emitOpEvent(ctx, ch, opEvent{Token: token, Kind: opEventPatchProgress, Patch: p})
		})
		emitOpEvent(ctx, ch, opEvent{Token: token, Kind: opEventPatchDone, PatchRes: res, PatchErr: buildErr})
		cancel()
	}()

	return tea.Batch(waitOpEvent(ch), m.spinner.Tick, tickCmd(token))
}

func (m *Model) patchReadiness() string {
	if m.lastPatch == nil {
		if !m.source {
			return "UNAVAILABLE"
		}
		return "NOT RUN"
	}
	return m.lastPatch.Status
}

func patchStageIndex(stage string) int {
	switch stage {
	case "manifest":
		return 1
	case "records":
		return 2
	case "rebuild":
		return 3
	case "fps60":
		return 4
	case "package":
		return 4
	case "write":
		return 5
	case "verify":
		return 6
	default:
		return 0
	}
}

func (m *Model) patchRunningBody(width int) []string {
	cw := maxInt(12, width-2)
	p := m.patchProg
	stage := p.Stage
	if stage == "" {
		stage = "preflight"
	}
	detail := p.Detail
	if detail == "" {
		detail = "working"
	}
	var lines []string
	lines = append(lines, m.spinner.View()+" "+m.st.Value.Render(
		truncateANSI(stage+" · "+detail, maxInt(10, cw-2))))
	lines = append(lines, "")

	steps := []string{
		"Preflight: source ledger and corpus validation",
		"Manifest: synchronize canonical hashes and counts",
		"Records: compose the selected edition",
		"Rebuild: changed MSBT banks",
		"Package: deterministic edition ZIP and optional FPS archive",
		"Write: atomic mod tree, archive and manifest",
		"Verify: re-read the published tree and archive",
	}
	current := patchStageIndex(stage)
	for i, step := range steps {
		prefix := m.st.Muted.Render("·")
		style := m.st.Muted
		switch {
		case i < current:
			prefix = m.st.Success.Render("✓")
			style = m.st.Body
		case i == current:
			prefix = m.st.Accent.Render("▸")
			style = m.st.Value
		}
		lines = append(lines, "  "+prefix+" "+style.Render(truncateANSI(step, maxInt(10, cw-6))))
	}
	lines = append(lines, "")

	if p.Total > 0 {
		pct := float64(p.Done) / float64(p.Total)
		barWidth := clampInt(cw-12, 10, 44)
		bar := asciiProgress(p.Done, p.Total, barWidth)
		if !m.noColor {
			m.progress.Width = barWidth
			bar = m.progress.ViewAs(pct) + fmt.Sprintf(" %3d%%", int(pct*100))
		}
		lines = append(lines, "  "+truncateANSI(bar, cw-2))
		lines = append(lines, "  "+m.st.Value.Render(fmt.Sprintf("%s / %s", comma(p.Done), comma(p.Total))))
	} else {
		lines = append(lines, "  "+m.st.Muted.Render("working through an indeterminate batch"))
	}
	lines = append(lines, "  "+m.st.Muted.Render("output "+truncateMiddle(m.patchOptions().OutputDir, maxInt(10, cw-8))))
	lines = append(lines, "  "+m.st.Muted.Render("elapsed "+formatDuration(m.opElapsed())))
	return lines
}

func (m *Model) patchFinishedBody(width int) []string {
	cw := maxInt(12, width-2)
	if m.patchErr != nil {
		return []string{
			m.badge("FAIL") + " " + m.st.Failure.Render(truncateANSI(m.patchErr.Error(), cw-7)),
			"",
			m.st.Muted.Render("The selected output directory was not treated as a successful build."),
			m.st.Muted.Render("Press esc to return, or d for diagnostics."),
		}
	}
	res := m.patchRes
	if res == nil {
		return []string{m.st.Muted.Render("No result available.")}
	}
	if !res.OK() {
		lines := []string{
			m.badge("FAIL") + " " + m.st.Failure.Render("patch build did not pass its checks"),
			"",
			m.metric("output", res.OutputDir, cw),
		}
		if res.ManifestPath != "" {
			lines = append(lines, m.metric("manifest", res.ManifestPath, cw))
		}
		for _, e := range res.Errors {
			lines = append(lines, "  "+m.st.Failure.Render(truncateANSI("error: "+e, cw-2)))
		}
		for _, w := range res.Warnings {
			lines = append(lines, "  "+m.st.Warning.Render(truncateANSI("warning: "+w, cw-2)))
		}
		if len(res.Errors) == 0 {
			lines = append(lines, "", m.st.Muted.Render("No error detail was reported; inspect diagnostics."))
		}
		return lines
	}

	passed, failed := checkCounts(res.Checks)
	var lines []string
	lines = append(lines,
		m.metric("edition", string(res.Edition), cw),
		m.metric("mod version", res.ModVersion, cw),
		m.metric("layout", res.Layout, cw),
		m.metric("mod root", res.ModRoot, cw),
		m.metric("output", res.OutputDir, cw),
		m.metric("dist", res.DistDir, cw),
		m.metric("manifest", res.ManifestPath, cw),
		m.metric("archive", res.ZipPath, cw),
		m.metric("records", fmt.Sprintf("%s composed · %s changed · %s unchanged · %s not emitted",
			comma(res.Records), comma(res.Changed), comma(res.Unchanged), comma(res.NotEmitted)), cw),
		m.metric("empty", fmt.Sprintf("%s intentionally empty emitted string(s)", comma(res.Empty)), cw),
		m.metric("safety", fmt.Sprintf("%s fallback · %s rejected real_en", comma(res.Fallbacks), comma(res.Rejections)), cw),
		m.metric("overrides", comma(res.Overrides), cw),
		m.metric("source repairs", comma(res.OfficialRepair), cw),
		m.metric("exefs patch", exefsSummary(res), cw),
		m.metric("exefs archive", res.ExeFSArchivePath, cw), m.metric("files", fmt.Sprintf("%s written · %s reused · %s stale removed",
			comma(res.Files), comma(res.ReusedFiles), comma(res.StaleRemoved)), cw),
		m.metric("romfs voice", romfsVoiceSummary(res), cw),
		m.metric("rebuild", fmt.Sprintf("%s cached · %s rebuilt · zip %s",
			comma(res.CacheHits), comma(res.CacheMisses), map[bool]string{true: "reused", false: "written"}[res.ZipReused]), cw),
		m.metric("size", fmt.Sprintf("%s compressed · %s decompressed · %s archive",
			humanBytes(res.CompressedSize), humanBytes(res.DecompressSize), humanBytes(res.ZipSize)), cw),
		m.metric("checks", fmt.Sprintf("%d passed · %d failed", passed, failed), cw),
		m.metric("elapsed", formatDuration(res.Elapsed()), cw),
		"",
		m.st.Success.Render("DELIVERABLES — "+res.DistDir),
	)
	for _, p := range deliveredDistFiles(res) {
		lines = append(lines, "  "+m.st.Value.Render(truncateANSI(p, cw-2)))
	}
	if len(deliveredDistFiles(res)) == 0 {
		lines = append(lines, "  "+m.st.Muted.Render("no final deliverable was produced"))
	}
	if res.ExeFSPath == "" {
		lines = append(lines, "  "+m.st.Muted.Render("undub: excluded from this build"))
	}
	if res.TitleLogoPath != "" {
		lines = append(lines, "  "+m.st.Muted.Render("title screen: replaced from "+res.TitleLogoInputPath))
	}
	if res.FPS60Path != "" {
		lines = append(lines, "  "+m.st.Muted.Render("fps 60: separate "+importer.PatchFPSModDir()+" add-on; enable it separately and use only at a 60 Hz present rate"))
	}
	lines = append(lines,
		"",
		m.st.Warning.Render("TEST / INCOMPLETE — this overlay is not release-ready."),
		m.st.Muted.Render("Validation: assets generated · binaries validated · package assembled"),
		m.st.Muted.Render("Runtime: loader-confirmed and in-game-confirmed are UNKNOWN_NOT_TESTED."),
		m.st.Muted.Render("Title id and game version are UNKNOWN; no title-id directory was invented."),
		m.st.Muted.Render("Install: copy the mod folder into the emulator's mod data location (load/<TitleID>/) so romfs/ and exefs/ load together."),
	)
	if len(res.Warnings) > 0 {
		lines = append(lines, "", m.st.Warning.Render("Warnings"))
		for _, w := range res.Warnings {
			lines = append(lines, "  "+m.st.Warning.Render(truncateANSI(w, cw-2)))
		}
	}
	return lines
}

func exefsSummary(res *importer.PatchResult) string {
	if res == nil || res.ExeFSPath == "" {
		return "disabled"
	}
	sha := res.ExeFSSHA
	if len(sha) > 12 {
		sha = sha[:12]
	}
	return fmt.Sprintf("%s · %s… · %d bytes", res.ExeFSPath, sha, res.ExeFSSize)
}

func romfsVoiceSummary(res *importer.PatchResult) string {
	if res == nil || res.RomFSVoicePath == "" {
		return "disabled"
	}
	return fmt.Sprintf("%s · %d/%d paths mapped · %d unmapped",
		res.RomFSVoicePath, res.RomFSVoiceMapped, res.RomFSVoiceEntries, res.RomFSVoiceUnmapped)
}

func deliveredDistFiles(res *importer.PatchResult) []string {
	if res == nil {
		return nil
	}
	candidates := []string{
		res.ZipPath,
		res.ExeFSArchivePath,
		res.FPS60ArchivePath,
		res.FPS60Path,
		res.ManifestDistPath,
	}
	out := make([]string, 0, len(candidates))
	for _, p := range candidates {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

// patchResultReport renders the plain-text patch summary used by diagnostics.
func patchResultReport(res *importer.PatchResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("PATCH BUILD\n")
	fmt.Fprintf(&b, "  status: %s\n", res.Status)
	fmt.Fprintf(&b, "  edition: %s\n", res.Edition)
	fmt.Fprintf(&b, "  mod version: %s\n", res.ModVersion)
	fmt.Fprintf(&b, "  layout: %s\n", res.Layout)
	fmt.Fprintf(&b, "  mod root: %s\n", res.ModRoot)
	fmt.Fprintf(&b, "  output: %s\n", res.OutputDir)
	fmt.Fprintf(&b, "  dist: %s\n", res.DistDir)
	fmt.Fprintf(&b, "  manifest: %s (%s)\n", res.ManifestPath, res.ManifestSHA)
	fmt.Fprintf(&b, "  manifest sync: %s (changed=%t, touched=%d, sha=%s)\n",
		res.ManifestSyncStatus, res.ManifestSyncChanged, res.ManifestSyncTouched, res.ManifestSyncSHA)
	fmt.Fprintf(&b, "  archive: %s\n", res.ZipPath)
	if res.ExeFSArchivePath != "" {
		fmt.Fprintf(&b, "  exefs archive: %s\n", res.ExeFSArchivePath)
	}
	if res.ManifestDistPath != "" {
		fmt.Fprintf(&b, "  manifest copy: %s (%s)\n", res.ManifestDistPath, res.ManifestDistSHA)
	}
	if res.FPS60ArchivePath != "" {
		fmt.Fprintf(&b, "  fps archive: %s (%s)\n", res.FPS60ArchivePath, res.FPS60ArchiveSHA)
	}
	if res.FPS60Path != "" {
		fmt.Fprintf(&b, "  fps ips: %s (%s, %d bytes)\n", res.FPS60Path, res.FPS60SHA, res.FPS60Size)
	}
	for _, p := range deliveredDistFiles(res) {
		fmt.Fprintf(&b, "  deliverable: %s\n", p)
	}
	if res.FPS60Path == "" {
		fmt.Fprintf(&b, "  fps 60: OFF (opt-in; no FPS record in this build)\n")
	}
	if res.ExeFSPath == "" {
		fmt.Fprintf(&b, "  undub: excluded from this build\n")
	} else {
		fmt.Fprintf(&b, "  undub: %s (build id %s)\n", res.ExeFSPath, res.ExeFSBuildID)
	}
	fmt.Fprintf(&b, "  records: %d composed / %d changed / %d unchanged / %d not emitted\n",
		res.Records, res.Changed, res.Unchanged, res.NotEmitted)
	fmt.Fprintf(&b, "  emitted empty: %d   safety fallbacks: %d   overrides: %d\n",
		res.Empty, res.Fallbacks, res.Overrides)
	fmt.Fprintf(&b, "  unsafe real_en rejections: %d (release-ready blocked)\n", res.Rejections)
	fmt.Fprintf(&b, "  source repairs: %d\n", res.OfficialRepair)
	if res.ExeFSPath != "" {
		fmt.Fprintf(&b, "  exefs patch: %s (%s, %d bytes, build %s)\n",
			res.ExeFSPath, res.ExeFSSHA, res.ExeFSSize, res.ExeFSBuildID)
		fmt.Fprintf(&b, "  exefs archive: %s (%s)\n", res.ExeFSArchivePath, res.ExeFSArchiveSHA)
	} else {
		fmt.Fprintf(&b, "  exefs patch: disabled\n")
	}
	if res.RomFSVoicePath != "" {
		fmt.Fprintf(&b, "  romfs voice: %s (%s, %d bytes, %d/%d mapped, %d unmapped)\n",
			res.RomFSVoicePath, res.RomFSVoiceSHA, res.RomFSVoiceSize,
			res.RomFSVoiceMapped, res.RomFSVoiceEntries, res.RomFSVoiceUnmapped)
	} else {
		fmt.Fprintf(&b, "  romfs voice: disabled\n")
	}
	if res.TitleLogoPath != "" {
		fmt.Fprintf(&b, "  title logo: %s (%s)\n", res.TitleLogoPath, res.TitleLogoSHA)
		fmt.Fprintf(&b, "  title logo plate: %s (%s)\n", res.TitleLogoInputPath, res.TitleLogoInputSHA)
	} else {
		fmt.Fprintf(&b, "  title logo: shipped logo kept (no prepared plate)\n")
	}
	fmt.Fprintf(&b, "  files: %d written / %d reused / %d stale removed\n",
		res.Files, res.ReusedFiles, res.StaleRemoved)
	fmt.Fprintf(&b, "  rebuild cache: %d hit / %d miss   zip: %d bytes / %d entries\n",
		res.CacheHits, res.CacheMisses, res.ZipSize, res.ZipEntries)
	fmt.Fprintf(&b, "  size: %d compressed / %d decompressed bytes\n", res.CompressedSize, res.DecompressSize)
	fmt.Fprintf(&b, "  elapsed: %s\n", res.Elapsed().Round(time.Millisecond))
	fmt.Fprintf(&b, "  validation: assets=%t binaries=%t package=%t loader=%s in-game=%s\n",
		res.Validation.AssetsGenerated, res.Validation.BinariesValidated, res.Validation.PackageAssembled,
		res.Validation.LoaderConfirmed, res.Validation.InGameConfirmed)
	fmt.Fprintf(&b, "  release_ready: false (TEST / INCOMPLETE)\n")
	for _, e := range res.Errors {
		fmt.Fprintf(&b, "  error: %s\n", e)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(&b, "  warning: %s\n", w)
	}
	return b.String()
}
