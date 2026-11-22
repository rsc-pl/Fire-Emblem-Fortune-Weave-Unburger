package importer

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type syntheticVoiceRecord struct {
	marker byte
	label  string
	path   string
}

func encodeSyntheticVoiceTable(records []syntheticVoiceRecord) []byte {
	var logical []byte
	for i, r := range records {
		marker := r.marker
		if marker == 0 {
			marker = voiceTableMarkerNormal
		}
		if i == 0 {
			logical = append(logical, marker)
		} else {
			logical = append(logical, marker, 0xff)
		}
		logical = append(logical, r.label...)
		logical = append(logical, 0xff)
		logical = append(logical, r.path...)
		logical = append(logical, 0xff)
	}
	logical = append(logical, voiceTableMarkerNormal, 0xff, 0xff)
	return xorVoiceTable(logical)
}

func syntheticVoicePair() (en, jp []byte) {
	en = encodeSyntheticVoiceTable([]syntheticVoiceRecord{
		{voiceTableMarkerNormal, "V_EN_AV_Test_Attack_00", "stream/V_EN/V/EN/AV/Test/V_EN_AV_Test_Attack_00.opus"},
		{voiceTableMarkerAltF9, "V_EN_SV_Test_Shop_00", "stream/V_EN/V/EN/SV/Test/V_EN_SV_Test_Shop_00.opus"},
		{voiceTableMarkerAltFD, "V_EN_MCID_chapter_01", "stream/V_EN/V/EN/MCID/V_EN_MCID_chapter_01.opus"},
	})
	jp = encodeSyntheticVoiceTable([]syntheticVoiceRecord{
		{voiceTableMarkerNormal, "V_JP_AV_Test_Attack_00", "stream/V_JP/V/JP/AV/Test/V_JP_AV_Test_Attack_00.opus"},
		{voiceTableMarkerAltF9, "V_JP_SV_Test_Shop_00", "stream/V_JP/V/JP/SV/Test/V_JP_SV_Test_Shop_00.opus"},
	})
	return en, jp
}

func TestVoiceRomFSTableRewrite(t *testing.T) {
	en, jp := syntheticVoicePair()
	orig := append([]byte(nil), en...)
	patch, data, err := buildVoiceRomFSTableFromData(en, jp, PatchModDir(EditionHonorifics))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(en, orig) {
		t.Fatal("source English table was modified in memory")
	}
	if patch.Path != "FEFW-UNBURGER-Honorifics/romfs/Sound/V_EN.bin" {
		t.Fatalf("path = %q", patch.Path)
	}
	if patch.Entries != 3 || patch.Mapped != 2 || patch.Unmapped != 1 {
		t.Fatalf("entries=%d mapped=%d unmapped=%d", patch.Entries, patch.Mapped, patch.Unmapped)
	}
	if len(data) != len(en) {
		t.Fatalf("rewritten size %d != source %d", len(data), len(en))
	}
	logical := xorVoiceTable(data)
	entries, err := parseVoiceTable(logical)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("rewritten entries = %d", len(entries))
	}
	// Labels, markers and every non-path byte stay identical.
	srcLogical := xorVoiceTable(orig)
	if len(srcLogical) != len(logical) {
		t.Fatal("logical size changed")
	}
	pathMask := make([]bool, len(logical))
	for _, e := range entries {
		for i := e.pathFrom; i < e.pathTo; i++ {
			pathMask[i] = true
		}
	}
	for i := range logical {
		if !pathMask[i] && logical[i] != srcLogical[i] {
			t.Fatalf("non-path byte %d changed", i)
		}
	}
	paths := []string{
		string(logical[entries[0].pathFrom:entries[0].pathTo]),
		string(logical[entries[1].pathFrom:entries[1].pathTo]),
		string(logical[entries[2].pathFrom:entries[2].pathTo]),
	}
	if !strings.HasPrefix(paths[0], "stream/V_JP/") || !strings.HasPrefix(paths[1], "stream/V_JP/") {
		t.Fatalf("mapped paths were not redirected: %q", paths)
	}
	if !strings.HasPrefix(paths[2], "stream/V_EN/") {
		t.Fatalf("unmapped record did not keep its original path: %q", paths[2])
	}
	for i, e := range entries {
		if string(logical[e.labelFrom:e.labelTo]) == "" {
			t.Fatalf("empty label %d", i)
		}
	}
	if patch.Mapped+patch.Unmapped != patch.Entries {
		t.Fatal("mapped+unmapped does not equal entries")
	}
}

func TestVoiceRomFSTableRejectsWrongShape(t *testing.T) {
	en, jp := syntheticVoicePair()
	// A path-length change cannot be represented in the byte-sized table.
	badJP := bytes.Replace(jp, xorVoiceTable([]byte("stream/V_JP/V/JP/AV/Test/V_JP_AV_Test_Attack_00.opus")),
		xorVoiceTable([]byte("stream/V_JP/V/JP/AV/Test/V_JP_AV_Test_Attack_00_long.opus")), 1)
	if _, _, err := buildVoiceRomFSTableFromData(en, badJP, "mod"); err == nil ||
		!strings.Contains(err.Error(), "path length changes") {
		t.Fatalf("expected path-length failure, got %v", err)
	}
	// A record with an unexpected marker must fail closed.
	badMarker := append([]byte(nil), en...)
	badMarker[0] = 0x01 ^ 0xff
	if _, _, err := buildVoiceRomFSTableFromData(badMarker, jp, "mod"); err == nil ||
		!strings.Contains(err.Error(), "known marker") {
		t.Fatalf("expected marker failure, got %v", err)
	}
	// No Japanese counterparts means there is no usable rewrite.
	if _, _, err := buildVoiceRomFSTableFromData(en, encodeSyntheticVoiceTable(nil), "mod"); err == nil {
		t.Fatal("empty Japanese table was accepted")
	}
}

func TestVoiceRomFSTableWrongImageFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "romfs", "Sound"), 0o755); err != nil {
		t.Fatal(err)
	}
	en, jp := syntheticVoicePair()
	if err := os.WriteFile(filepath.Join(dir, "romfs", "Sound", "V_EN.bin"), en, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "romfs", "Sound", "V_JP.bin"), jp, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := BuildVoiceRomFSTable(Config{SourceRoot: dir}, "mod")
	if err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("expected size/hash failure for synthetic table, got %v", err)
	}
}

func TestVoiceRomFSTableArchivePath(t *testing.T) {
	en, jp := syntheticVoicePair()
	patch, data, err := buildVoiceRomFSTableFromData(en, jp, PatchModDir(EditionHonorifics))
	if err != nil {
		t.Fatal(err)
	}
	modRoot := PatchModDir(EditionHonorifics)
	exefsPath := voiceExeFSInstallPath(modRoot, voiceExeFSBuildID)
	exefsData := buildVoiceExeFSIPS(voiceExeFSReplacements)
	built := map[string]*builtBank{
		patch.Path: {
			file: PatchFile{
				Path:   patch.Path,
				Bank:   "Sound",
				Format: "raw",
			},
			compress: data,
		},
		exefsPath: {
			file: PatchFile{
				Path:   exefsPath,
				Bank:   "ExeFS",
				Format: "raw",
			},
			compress: exefsData,
		},
	}
	archive, err := buildPatchArchive(modRoot, built)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyPatchArchive(archive, modRoot, built); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	foundVoice, foundExeFS := false, false
	for _, f := range zr.File {
		if f.Name == patch.Path {
			foundVoice = true
		}
		if f.Name == exefsPath {
			foundExeFS = true
		}
		for _, forbidden := range []string{"atmosphere/", "ns2jb-modloader/", "exefs_patches/"} {
			if strings.HasPrefix(f.Name, forbidden) {
				t.Fatalf("archive contains detached loader path %q", f.Name)
			}
		}
	}
	if !foundVoice || !foundExeFS {
		t.Fatalf("archive missing entries: voice=%t exefs=%t", foundVoice, foundExeFS)
	}
}

func TestVoiceRomFSTableNoDetachedRoots(t *testing.T) {
	en, jp := syntheticVoicePair()
	patch, _, err := buildVoiceRomFSTableFromData(en, jp, PatchModDir(EditionHonorifics))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"atmosphere", "ns2jb-modloader", "exefs_patches"} {
		if strings.HasPrefix(patch.Path, forbidden+"/") || strings.Contains(patch.Path, "/"+forbidden+"/") {
			t.Fatalf("voice table path uses detached root %q: %s", forbidden, patch.Path)
		}
	}
	if !strings.HasPrefix(patch.Path, PatchModDir(EditionHonorifics)+"/romfs/Sound/") {
		t.Fatalf("voice table is not inside the mod's romfs layer: %s", patch.Path)
	}
}

func patchLiveConfig(t *testing.T) (Config, bool) {
	t.Helper()
	if os.Getenv("FEFW_VOICE_LIVE") != "1" && os.Getenv("FEFW_PATCH_LIVE") != "1" {
		return Config{}, false
	}
	root := projectRootForTest(t)
	cfg := DefaultConfig()
	cfg.ProjectRoot = root
	cfg.SourceRoot = filepath.Join(root, cfg.SourceRoot)
	cfg.TranslationsDir = filepath.Join(root, cfg.TranslationsDir)
	cfg.EvidenceDir = filepath.Join(root, cfg.EvidenceDir)
	cfg.ReportsDir = filepath.Join(root, cfg.ReportsDir)
	cfg.WorkDir = filepath.Join(root, cfg.WorkDir)
	return cfg, true
}

func TestVoiceRomFSTableLiveSource(t *testing.T) {
	cfg, ok := patchLiveConfig(t)
	if !ok {
		t.Skip("set FEFW_VOICE_LIVE=1 or FEFW_PATCH_LIVE=1 to verify the staged voice tables")
	}
	patch, data, err := BuildVoiceRomFSTable(cfg, PatchModDir(EditionHonorifics))
	if err != nil {
		t.Fatal(err)
	}
	if patch.Entries < 60000 || patch.Mapped < 60000 {
		t.Fatalf("unexpected live table census: entries=%d mapped=%d", patch.Entries, patch.Mapped)
	}
	if patch.Mapped+patch.Unmapped != patch.Entries {
		t.Fatal("live mapped+unmapped does not equal entries")
	}
	if patch.Unmapped > 100 {
		t.Fatalf("too many unmapped live records: %d", patch.Unmapped)
	}
	if len(data) != voiceTableENSize {
		t.Fatalf("rewritten live table size %d != %d", len(data), voiceTableENSize)
	}
	if shaBytes(data) == voiceTableENSHA256 {
		t.Fatal("rewritten live table is byte-identical to English source")
	}
	entries, err := parseVoiceTable(xorVoiceTable(data))
	if err != nil {
		t.Fatal(err)
	}
	logical := xorVoiceTable(data)
	mapped := 0
	for _, e := range entries {
		if bytes.HasPrefix(logical[e.pathFrom:e.pathTo], []byte("stream/V_JP/")) {
			mapped++
		}
	}
	if mapped != patch.Mapped {
		t.Fatalf("live mapped count %d != manifest %d", mapped, patch.Mapped)
	}
	if testing.Verbose() {
		fmt.Printf("live voice table: entries=%d mapped=%d unmapped=%d size=%d\n",
			patch.Entries, patch.Mapped, patch.Unmapped, len(data))
	}
}
