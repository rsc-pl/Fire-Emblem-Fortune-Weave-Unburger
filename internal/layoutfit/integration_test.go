package layoutfit

import (
	"os"
	"path/filepath"
	"testing"

	"fefw/internal/msbt"
)

// TestIntegrationTutorialDescriptions measures the eleven tutorial
// descriptions that were re-flowed for the current editorial pass against the
// only full-description widget in the UI: Common_TutorialInfo/L_Body/T_Txt.
//
// It only runs when FEFW_LAYOUT_FIT_ASSETS points at a private directory with
// the decompressed assets (layouts under <dir>/commonmenu/blyt and fonts at the
// top level). The repository never stores those files.
func TestIntegrationTutorialDescriptions(t *testing.T) {
	dir := os.Getenv("FEFW_LAYOUT_FIT_ASSETS")
	if dir == "" {
		t.Skip("set FEFW_LAYOUT_FIT_ASSETS to a directory with decompressed UI assets")
	}

	fonts, err := loadFontDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := parseFile(filepath.Join(dir, "commonmenu", "blyt", "Common_TutorialInfo.bflyt"), ParseLayout)
	if err != nil {
		t.Fatal(err)
	}
	pane, ok := findPane(layout, "L_Body/T_Txt")
	if !ok {
		t.Fatal("Common_TutorialInfo has no L_Body/T_Txt pane")
	}
	if pane.Width != 1200 || pane.Height != 140 {
		t.Fatalf("tutorial body box = %vx%v, want the 1200x140 part override", pane.Width, pane.Height)
	}
	if pane.FontName != "System.fcpx" || pane.FontSizeX != 24.5 {
		t.Fatalf("tutorial body font = %q %.2f", pane.FontName, pane.FontSizeX)
	}

	texts, err := readMSBTLabels(filepath.Join(dir, "Tutorial.r433.msbt"))
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{
		"MID_TUT_Hub_Spire_m01_001",
		"MID_TUT_Hub_Spire_m01_002",
		"MID_TUT_Hub_Merge_m01_001",
		"MID_TUT_Hub_Scout_m01_002",
		"MID_TUT_Hub_AdventBonds_m01_001",
		"MID_TUT_Hub_SideStory_m01_001",
		"MID_TUT_Bmap_BondsParticipation_m01_001",
		"MID_TUT_Bmap_BondsParticipation_m01_002",
		"MID_TUT_ShortBattle_EventBattle_m01_002",
		"MID_TUT_Root_SalvationTAL_m01_002",
		"MID_TUT_Root_Allowance_m01_001",
	}
	for _, id := range ids {
		text, ok := texts[id]
		if !ok {
			t.Errorf("%s: no text in Tutorial.r433.msbt", id)
			continue
		}
		fd, err := Check("Common_TutorialInfo", *pane, id, text, fonts)
		if err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		t.Logf("%s: %d line(s), widest %.1f of %.1f (%.1f%%), height %.1f of %.1f (%.1f%%)",
			id, len(fd.Lines), fd.MaxLineWidth, fd.Width, fd.WidthPercent(),
			fd.UsedHeight, fd.Height, fd.HeightPercent())
		if fd.WidthOverflow || fd.HeightOverflow || fd.Truncated {
			t.Errorf("%s: %s", id, fd.Status())
		}
	}
}

// TestIntegrationConfirmSlot documents the one confirm-screen box that the
// installed text does not fit: the unlabelled 208x50 override on
// UnitMakeConfirm/L_MenuItem01/T_Txt. The statically labelled 288.3-wide pane
// for the same message fits, so the result is reported rather than asserted as
// a defect of the layout.
func TestIntegrationConfirmSlot(t *testing.T) {
	dir := os.Getenv("FEFW_LAYOUT_FIT_ASSETS")
	if dir == "" {
		t.Skip("set FEFW_LAYOUT_FIT_ASSETS to a directory with decompressed UI assets")
	}
	fonts, err := loadFontDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := parseFile(filepath.Join(dir, "unitmake", "blyt", "UnitMakeConfirm.bflyt"), ParseLayout)
	if err != nil {
		t.Fatal(err)
	}
	narrow, ok := findPane(layout, "L_MenuItem01/T_Txt")
	if !ok {
		t.Fatal("UnitMakeConfirm has no L_MenuItem01/T_Txt pane")
	}
	if narrow.Width != 208 || narrow.Height != 50 {
		t.Fatalf("L_MenuItem01/T_Txt = %vx%v, want the 208x50 part override", narrow.Width, narrow.Height)
	}
	wide, ok := findPane(layout, "L_MenuItem02/T_Txt")
	if !ok {
		t.Fatal("UnitMakeConfirm has no L_MenuItem02/T_Txt pane")
	}
	texts, err := readMSBTLabels(filepath.Join(dir, "System_Hub.r433.msbt"))
	if err != nil {
		t.Fatal(err)
	}
	const id = "MID_CharaMaking_Confirm_RemakeAppearance"
	text, ok := texts[id]
	if !ok {
		t.Fatalf("System_Hub.r433.msbt has no %s", id)
	}
	n, err := Check("UnitMakeConfirm", *narrow, id, text, fonts)
	if err != nil {
		t.Fatal(err)
	}
	w, err := Check("UnitMakeConfirm", *wide, id, text, fonts)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%q: narrow slot %d line(s) natural %.1f/%.1f, height %.1f/%.1f; wide slot %d line(s) %.1f/%.1f",
		text, len(n.Lines), n.NaturalWidth, n.Width, n.UsedHeight, n.Height, len(w.Lines), w.MaxLineWidth, w.Width)
	if !n.Wraps || !n.HeightOverflow {
		t.Errorf("narrow 208x50 slot did not report the expected wrap/height overflow: wraps=%v height=%.1f/%.1f",
			n.Wraps, n.UsedHeight, n.Height)
	}
	if w.Wraps || w.HeightOverflow || w.WidthOverflow {
		t.Errorf("wide 288.3x128 slot should hold the message on one line: wraps=%v height=%.1f/%.1f width=%.1f/%.1f",
			w.Wraps, w.UsedHeight, w.Height, w.MaxLineWidth, w.Width)
	}
}

func loadFontDir(dir string) (*FontSet, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	set := NewFontSet()
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".bffnt" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		f, err := ParseFont(data)
		if err != nil {
			return nil, err
		}
		f.Name = e.Name()
		set.Add(f)
	}
	return set, nil
}

func parseFile[T any](path string, parse func([]byte) (*T, error)) (*T, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(data)
}

func findPane(l *Layout, path string) (*TextPane, bool) {
	for i := range l.Panes {
		if l.Panes[i].Path == path {
			return &l.Panes[i], true
		}
	}
	return nil, false
}

func readMSBTLabels(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := msbt.Parse(data)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for idx, labels := range f.LBL1.ByIndex {
		if int(idx) >= len(f.TXT2.Strings) {
			continue
		}
		text, _, err := msbt.EncodeText(f.TXT2.Strings[idx])
		if err != nil {
			return nil, err
		}
		for _, l := range labels {
			out[l] = text
		}
	}
	return out, nil
}
