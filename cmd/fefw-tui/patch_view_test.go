package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"fefw/internal/importer"
)

func TestPatchSetupViewAndEditionToggle(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	if m.screen != screenPatchSetup {
		t.Fatalf("screen=%v, want patch setup", m.screen)
	}
	view := m.View()
	assertViewBounds(t, view, m.width, m.height)
	for _, want := range []string{"BUILD PATCH", "Canonical / Honorifics", "No-Honorifics", "INPUTS", "PREFLIGHT"} {
		if !strings.Contains(view, want) {
			t.Fatalf("patch setup missing %q:\n%s", want, view)
		}
	}
	if !strings.Contains(m.patchOutput.Value(), "honorifics") {
		t.Fatalf("default output path not edition-specific: %q", m.patchOutput.Value())
	}

	m.Update(keyRunes("e"))
	if m.patchEdition != importer.EditionNoHonorifics {
		t.Fatalf("edition=%q", m.patchEdition)
	}
	if !strings.Contains(m.patchOutput.Value(), "no-honorifics") {
		t.Fatalf("output path did not follow edition: %q", m.patchOutput.Value())
	}
	noHonView := m.View()
	assertViewBounds(t, noHonView, m.width, m.height)
	for _, want := range []string{"No-Honorifics", "no-honorifics.json"} {
		if !strings.Contains(noHonView, want) {
			t.Fatalf("no-honorifics setup missing %q:\n%s", want, noHonView)
		}
	}
}

func TestPatchUndubToggleDefaultsOnAndOptsOut(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	if !m.patchUndub {
		t.Fatal("undub must be included by default")
	}
	view := m.View()
	if !strings.Contains(view, "INCLUDED (default)") {
		t.Fatalf("setup does not show the default undub state:\n%s", view)
	}
	m.Update(keyRunes("u"))
	if m.patchUndub {
		t.Fatal("u did not disable undub")
	}
	if m.patchOptions().NoUndub != true {
		t.Fatalf("options do not carry the undub opt-out: %+v", m.patchOptions())
	}
	if !strings.Contains(m.View(), "EXCLUDED") {
		t.Fatalf("setup does not show the undub opt-out:\n%s", m.View())
	}
	m.Update(keyRunes("u"))
	if !m.patchUndub || m.patchOptions().NoUndub {
		t.Fatal("u did not restore the default undub setting")
	}
}

func TestPatchSetupBlocksBuildWithoutAuthenticatedSource(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("build should not start without staged authenticated source")
	}
	if m.opRunning || m.screen != screenPatchSetup {
		t.Fatalf("build started despite blocking preflight: running=%v screen=%v", m.opRunning, m.screen)
	}
	if !strings.Contains(m.notice, "blocking") {
		t.Fatalf("blocking notice missing: %q", m.notice)
	}
	view := m.View()
	assertViewBounds(t, view, m.width, m.height)
	if strings.Contains(view, "[RUNNING]") {
		t.Fatalf("setup view claims a running build:\n%s", view)
	}
}

func TestPatchOutputEditingAndRestore(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	original := m.patchOutput.Value()

	m.Update(keyRunes("o"))
	if !m.patchEditing {
		t.Fatal("output editor did not activate")
	}
	m.patchOutput.SetValue("custom/patch-out")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.patchEditing {
		t.Fatal("enter did not close the output editor")
	}
	if m.patchOutput.Value() != "custom/patch-out" || m.patchAutoOut {
		t.Fatalf("custom output path not retained: %q auto=%v", m.patchOutput.Value(), m.patchAutoOut)
	}

	m.Update(keyRunes("o"))
	m.patchOutput.SetValue("discarded")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.patchEditing {
		t.Fatal("esc did not close the output editor")
	}
	if m.patchOutput.Value() != "custom/patch-out" {
		t.Fatalf("esc did not restore the accepted path: %q", m.patchOutput.Value())
	}
	if original == "" {
		t.Fatal("fixture default output path is empty")
	}
}

func TestPatchFinishedViewRendersSummaryAndWarnings(t *testing.T) {
	m := newTestModel(t)
	m.screen = screenOperation
	m.opKind = opPatch
	m.patchRes = &importer.PatchResult{
		SchemaVersion:    1,
		Status:           "PASS",
		Edition:          importer.EditionHonorifics,
		OutputDir:        ".local/work/patch-build/honorifics",
		DistDir:          ".local/dist",
		ManifestPath:     ".local/work/patch-build/honorifics/BUILD_MANIFEST.json",
		ManifestSHA:      "abc",
		Layout:           importer.PatchLayoutLayeredFS,
		ModRoot:          "FEFW-UNBURGER-Honorifics",
		ZipName:          "FEFW-UNBURGER-Honorifics-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		ZipPath:          ".local/dist/FEFW-UNBURGER-Honorifics-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		ExeFSArchivePath: ".local/dist/FEFW-UNBURGER-Honorifics-exefs-patches-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		ZipSize:          1024,
		ZipEntries:       449,
		CacheHits:        12,
		CacheMisses:      437,
		Validation: importer.PatchValidation{
			AssetsGenerated: true, BinariesValidated: true, PackageAssembled: true,
			LoaderConfirmed: "UNKNOWN_NOT_TESTED", InGameConfirmed: "UNKNOWN_NOT_TESTED", Runtime: "UNKNOWN_NOT_TESTED",
		},
		Banks:          523,
		ChangedBanks:   449,
		Records:        81103,
		Emitted:        81103,
		Changed:        18500,
		Unchanged:      62603,
		NotEmitted:     0,
		Fallbacks:      1,
		Overrides:      0,
		Empty:          4,
		Files:          449,
		ReusedFiles:    12,
		StaleRemoved:   1,
		CompressedSize: 27 * 1024 * 1024,
		DecompressSize: 26 * 1024 * 1024,
		Checks:         map[string]bool{"manifest_schema": true, "record_mapping": true},
		Warnings:       []string{"one record retained official_en"},
		Started:        time.Now().Add(-2 * time.Second),
		Finished:       time.Now(),
	}
	view := m.View()
	assertViewBounds(t, view, m.width, m.height)
	for _, want := range []string{"BUILD PATCH", "[PASS]", "TEST / INCOMPLETE", "records", "files", "manifest", "archive", "layeredfs", "UNKNOWN_NOT_TESTED", "Warnings", "DELIVERABLES", ".local/dist", ".local/dist/FEFW-UNBURGER-Honorifics-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip", ".local/dist/FEFW-UNBURGER-Honorifics-exefs-patches-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip"} {
		if !strings.Contains(view, want) {
			t.Fatalf("patch result missing %q:\n%s", want, view)
		}
	}

	m.resize(60, 20)
	compact := m.View()
	assertViewBounds(t, compact, 60, 20)
	if !strings.Contains(compact, "TEST / INCOMPLETE") {
		t.Fatalf("compact patch result lost the release warning:\n%s", compact)
	}
}

func TestPatchFailureViewRendersErrors(t *testing.T) {
	m := newTestModel(t)
	m.screen = screenOperation
	m.opKind = opPatch
	m.patchRes = &importer.PatchResult{
		SchemaVersion: 1,
		Status:        "FAIL",
		Edition:       importer.EditionHonorifics,
		OutputDir:     ".local/work/patch-build/honorifics",
		ManifestPath:  ".local/work/patch-build/honorifics/BUILD_MANIFEST.json",
		Errors:        []string{"source ledger: source hash changed"},
		Checks:        map[string]bool{},
		Started:       time.Now().Add(-time.Second),
		Finished:      time.Now(),
	}
	view := m.View()
	assertViewBounds(t, view, m.width, m.height)
	for _, want := range []string{"[FAIL]", "source hash changed", "manifest"} {
		if !strings.Contains(view, want) {
			t.Fatalf("patch failure missing %q:\n%s", want, view)
		}
	}
}

func TestPatchResultReportIsPlainAndMarkedIncomplete(t *testing.T) {
	res := &importer.PatchResult{
		Status:       "PASS",
		Edition:      importer.EditionNoHonorifics,
		OutputDir:    ".local/work/patch-build/no-honorifics",
		DistDir:      ".local/dist",
		ManifestPath: ".local/work/patch-build/no-honorifics/BUILD_MANIFEST.json",
		ManifestSHA:  "abc",
		Layout:       importer.PatchLayoutLayeredFS,
		ModRoot:      "FEFW-UNBURGER-No-Honorifics",
		ZipPath:      ".local/dist/FEFW-UNBURGER-No-Honorifics-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		Validation: importer.PatchValidation{
			AssetsGenerated: true, BinariesValidated: true, PackageAssembled: true,
			LoaderConfirmed: "UNKNOWN_NOT_TESTED", InGameConfirmed: "UNKNOWN_NOT_TESTED", Runtime: "UNKNOWN_NOT_TESTED",
		},
		Records: 10, Changed: 2, Unchanged: 8, Files: 1,
		CompressedSize: 1000, DecompressSize: 900,
		Warnings: []string{"fallback"},
		Started:  time.Now().Add(-time.Second), Finished: time.Now(),
	}
	report := patchResultReport(res)
	if strings.Contains(report, "\x1b[") {
		t.Fatal("patch report contains ANSI")
	}
	for _, want := range []string{"PATCH BUILD", "status: PASS", "edition: no-honorifics", "layout: layeredfs", "dist: .local/dist", "archive:", "deliverable:", "loader=UNKNOWN_NOT_TESTED", "release_ready: false", "warning: fallback"} {
		if !strings.Contains(report, want) {
			t.Fatalf("patch report missing %q:\n%s", want, report)
		}
	}
}

func TestPatchOverwriteConfirmationBeforeReplacingOwnedOutput(t *testing.T) {
	m := newTestModel(t)

	// Preflight needs the authenticated source directories and a ledger file.
	sourceMsg := filepath.Join(m.root, ".local", "_incoming", "fefw-original-sources", "romfs", "Msg")
	for _, locale := range []string{"JPja", "USen"} {
		if err := os.MkdirAll(filepath.Join(sourceMsg, locale), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	evidence := filepath.Join(m.root, ".local", "technical", "evidence")
	if err := os.MkdirAll(evidence, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evidence, "SOURCE_HASH_LEDGER.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// An owned output from a previous patch build requires an explicit second
	// enter before it can be replaced.
	out := filepath.Join(m.root, "owned-patch-output")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`{"schema_version":1,"kind":"fefw-patch","files":[]}` + "\n")
	if err := os.WriteFile(filepath.Join(out, "BUILD_MANIFEST.json"), manifest, 0o644); err != nil {
		t.Fatal(err)
	}

	m.Update(keyRunes("p"))
	m.patchOutput.SetValue(out)
	m.patchAutoOut = false
	m.refreshPatchPreflight()
	if m.patchPre == nil || !m.patchPre.OutputExists || !m.patchPre.OutputOwned || m.patchPre.OutputFiles != 1 {
		t.Fatalf("owned output preflight: %+v err=%s", m.patchPre, m.patchPreErr)
	}

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || m.opRunning {
		t.Fatalf("build started before overwrite confirmation: cmd=%v running=%v", cmd != nil, m.opRunning)
	}
	if !m.patchConfirm {
		t.Fatal("overwrite confirmation was not requested")
	}
	view := m.View()
	assertViewBounds(t, view, m.width, m.height)
	for _, want := range []string{"WARN", "Press enter again", "confirm replace"} {
		if !strings.Contains(view, want) {
			t.Fatalf("confirmation view missing %q:\n%s", want, view)
		}
	}

	// Esc cancels the replacement and leaves the owned output untouched.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.patchConfirm || m.opRunning {
		t.Fatalf("esc did not cancel confirmation: confirm=%v running=%v", m.patchConfirm, m.opRunning)
	}
	if b, err := os.ReadFile(filepath.Join(out, "BUILD_MANIFEST.json")); err != nil || string(b) != string(manifest) {
		t.Fatalf("owned output was touched before confirmation: %v %q", err, b)
	}

	// A second enter on the confirm prompt is allowed to launch the operation.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.patchConfirm {
		t.Fatal("second attempt did not re-enter confirmation")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !m.opRunning {
		t.Fatalf("confirmed replacement did not start: cmd=%v running=%v notice=%q", cmd != nil, m.opRunning, m.notice)
	}
	m.cancelOp()
}

func TestPatchFPSToggleDefaultsOffAndOptsIn(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	if m.patchFPS {
		t.Fatal("60 FPS must be off by default")
	}
	if m.patchOptions().BuildFPS {
		t.Fatal("default patch options must not opt into 60 FPS")
	}
	view := m.View()
	if !strings.Contains(view, "OFF (opt-in)") {
		t.Fatalf("setup does not show the default 60 FPS state:\n%s", view)
	}
	m.Update(keyRunes("f"))
	if !m.patchFPS {
		t.Fatal("f did not enable 60 FPS")
	}
	if !m.patchOptions().BuildFPS {
		t.Fatalf("options do not carry the 60 FPS opt-in: %+v", m.patchOptions())
	}
	if !m.patchUndub {
		t.Fatal("the 60 FPS toggle must not change undub")
	}
	if !strings.Contains(m.View(), "ON") || !strings.Contains(m.View(), "separate 60 Hz IPS") {
		t.Fatalf("setup does not show the 60 FPS opt-in:\n%s", m.View())
	}
	m.Update(keyRunes("f"))
	if m.patchFPS || m.patchOptions().BuildFPS {
		t.Fatal("f did not restore the default 60 FPS setting")
	}
	if !strings.Contains(m.View(), "OFF (opt-in)") {
		t.Fatalf("setup did not restore the 60 FPS off state:\n%s", m.View())
	}
}

func TestPatchResultsListEveryDistDeliverable(t *testing.T) {
	m := newTestModel(t)
	m.screen = screenOperation
	m.opKind = opPatch
	dist := ".local/dist"
	paths := []string{
		dist + "/FEFW-UNBURGER-Honorifics-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		dist + "/FEFW-UNBURGER-Honorifics-exefs-patches-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		dist + "/FEFW-UNBURGER-FPS60-patches-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip",
		dist + "/FEFW-UNBURGER-FPS60-DB93B0125F4850601D61C3EDDE012F8EB2ECFE77.ips",
		dist + "/FEFW-UNBURGER-Honorifics-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN-BUILD_MANIFEST.json",
	}
	m.patchRes = &importer.PatchResult{
		SchemaVersion:    1,
		Status:           "PASS",
		Edition:          importer.EditionHonorifics,
		OutputDir:        ".local/work/patch-build/honorifics",
		DistDir:          dist,
		ManifestPath:     ".local/work/patch-build/honorifics/BUILD_MANIFEST.json",
		ManifestSHA:      "abc",
		ManifestDistPath: paths[4],
		ManifestDistSHA:  "def",
		Layout:           importer.PatchLayoutLayeredFS,
		ModRoot:          "FEFW-UNBURGER-Honorifics",
		ZipPath:          paths[0],
		ExeFSArchivePath: paths[1],
		FPS60ArchivePath: paths[2],
		FPS60Path:        paths[3],
		FPS60SHA:         "eb56d4c46fab9b4b256ff5e81074d4de32092af78e2f66efa98d178bf1fc2b35",
		FPS60Size:        139,
		Validation: importer.PatchValidation{
			AssetsGenerated: true, BinariesValidated: true, PackageAssembled: true,
			LoaderConfirmed: "UNKNOWN_NOT_TESTED", InGameConfirmed: "UNKNOWN_NOT_TESTED", Runtime: "UNKNOWN_NOT_TESTED",
		},
		Checks:   map[string]bool{"manifest_schema": true},
		Started:  time.Now().Add(-time.Second),
		Finished: time.Now(),
	}
	view := m.View()
	assertViewBounds(t, view, m.width, m.height)
	if !strings.Contains(view, "DELIVERABLES — "+dist) {
		t.Fatalf("deliverables header missing:\n%s", view)
	}
	for _, p := range paths {
		if !strings.Contains(view, p) {
			t.Fatalf("result does not list the dist deliverable %q:\n%s", p, view)
		}
		rest := strings.TrimPrefix(p, dist+"/")
		if rest == p || strings.Contains(rest, "/") {
			t.Fatalf("deliverable %q is not a flat file directly in %s", p, dist)
		}
	}
}

func TestPatchTitleLogoToggleDefaultsAutoAndOptsOut(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	if !m.patchTitleLogo {
		t.Fatal("title-screen plate import must default to automatic")
	}
	if m.patchOptions().SkipTitleLogo {
		t.Fatalf("default options must not skip the plate: %+v", m.patchOptions())
	}
	view := m.View()
	if !strings.Contains(view, "title logo") || !strings.Contains(view, "AUTO") {
		t.Fatalf("setup does not show the automatic title logo state:\n%s", view)
	}
	if !strings.Contains(view, importer.TitleLogoInputRelPath) {
		t.Fatalf("preflight does not name the documented plate path:\n%s", view)
	}
	m.Update(keyRunes("t"))
	if m.patchTitleLogo {
		t.Fatal("t did not disable the plate import")
	}
	if !m.patchOptions().SkipTitleLogo {
		t.Fatalf("options do not carry the plate opt-out: %+v", m.patchOptions())
	}
	if !strings.Contains(m.View(), "OFF") {
		t.Fatalf("setup does not show the plate opt-out:\n%s", m.View())
	}
	m.Update(keyRunes("t"))
	if !m.patchTitleLogo || m.patchOptions().SkipTitleLogo {
		t.Fatal("t did not restore the automatic plate import")
	}
}

func TestPatchSetupShowsInvalidTitlePlate(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("p"))
	// Preflight in the fixture has no staged plate; inject the invalid state the
	// importer would report for a wrong-size file.
	pre := *m.patchPre
	pre.TitleLogo = importer.TitleLogoOption{
		Path:    importer.TitleLogoInputRelPath,
		Present: true,
		Width:   700,
		Height:  280,
		Error:   "700x280 is not the locked 1400x560",
	}
	m.patchPre = &pre
	view := m.View()
	if !strings.Contains(view, "FAIL") {
		t.Fatalf("an invalid plate is not shown as a failure:\n%s", view)
	}
	if !strings.Contains(view, "title-screen plate rejected") {
		t.Fatalf("the invalid plate diagnostic is missing:\n%s", view)
	}
}

func TestHelpMentionsTitleLogoPath(t *testing.T) {
	m := newTestModel(t)
	m.Update(keyRunes("?"))
	view := m.View()
	if !strings.Contains(view, "TITLE SCREEN") {
		t.Fatalf("help has no title-screen section:\n%s", view)
	}
	if !strings.Contains(view, importer.TitleLogoInputRelPath) {
		t.Fatalf("help does not document the plate path:\n%s", view)
	}
}
