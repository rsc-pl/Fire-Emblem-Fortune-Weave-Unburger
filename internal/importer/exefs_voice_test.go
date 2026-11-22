package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVoiceExeFSIPSLayout(t *testing.T) {
	patch := buildVoiceExeFSIPS(voiceExeFSReplacements)
	const wantHex = "4950533332" +
		"009268380004" + "7f320439" +
		"008b26700004" + "df320439" +
		"016d5f800004" + "7f320439" +
		"45454f46"
	if got := hex.EncodeToString(patch); got != wantHex {
		t.Fatalf("IPS32 bytes differ:\n got %s\nwant %s", got, wantHex)
	}
	if len(patch) != 39 {
		t.Fatalf("patch size %d, want 39", len(patch))
	}
	for _, r := range voiceExeFSReplacements {
		if r.original == r.repl {
			t.Fatalf("%s replacement is a no-op", r.name)
		}
		if got := voiceExeFSUncompressedOff + r.vaddr; got < 0x100 || got > 0x1a452f0 {
			t.Fatalf("%s offset 0x%x outside .text", r.name, got)
		}
	}
}

func TestVoiceExeFSIPSRoundTrip(t *testing.T) {
	// The target vaddrs are relative to the decompressed .text base. Apply the
	// patch to a synthetic image containing the recorded original words at
	// those addresses and verify the replacements and unchanged neighbours.
	image := make([]byte, 0x1a452f0)
	for _, r := range voiceExeFSReplacements {
		copy(image[r.vaddr:], r.original[:])
		image[r.vaddr-1] = 0xaa
		image[r.vaddr+4] = 0xbb
	}
	patch := buildVoiceExeFSIPS(voiceExeFSReplacements)
	if !bytes.HasPrefix(patch, []byte("IPS32")) || !bytes.HasSuffix(patch, []byte("EEOF")) {
		t.Fatal("bad IPS32 envelope")
	}
	p := 5
	for p < len(patch) {
		if bytes.Equal(patch[p:p+4], []byte("EEOF")) {
			p += 4
			break
		}
		off := int(patch[p])<<24 | int(patch[p+1])<<16 | int(patch[p+2])<<8 | int(patch[p+3])
		n := int(patch[p+4])<<8 | int(patch[p+5])
		p += 6
		// The loader subtracts the 0x100 protected header before writing.
		mapped := off - voiceExeFSUncompressedOff
		copy(image[mapped:], patch[p:p+n])
		p += n
	}
	for _, r := range voiceExeFSReplacements {
		if got := image[r.vaddr : r.vaddr+4]; !bytes.Equal(got, r.repl[:]) {
			t.Fatalf("%s not patched: %x", r.name, got)
		}
		if image[r.vaddr-1] != 0xaa || image[r.vaddr+4] != 0xbb {
			t.Fatalf("%s clobbered adjacent bytes", r.name)
		}
	}
}

func TestVoiceExeFSPatchFailsClosedOnUnknownExecutable(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "exefs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exefs", "main"), []byte("NSO0"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := BuildVoiceExeFSPatch(Config{SourceRoot: dir}, PatchModDir(EditionHonorifics))
	if err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("expected size mismatch failure, got %v", err)
	}
}

func TestVoiceExeFSBuildFailsClosedWithoutExeFS(t *testing.T) {
	// A build without an authenticated executable must fail closed instead of
	// silently emitting a text-only patch.
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	opt := PatchOptions{
		Config:              fx.cfg,
		Edition:             EditionHonorifics,
		OutputDir:           filepath.Join(fx.root, "out", "no-exefs"),
		SkipVoiceRomFSPatch: true,
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if res == nil || res.OK() {
		t.Fatalf("expected a missing exefs/main failure, got result %+v", res)
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "exefs") {
		t.Fatalf("unexpected failure: %v", res.Errors)
	}
}

func TestVoiceExeFSInstallPath(t *testing.T) {
	modRoot := PatchModDir(EditionHonorifics)
	got := voiceExeFSInstallPath(modRoot, voiceExeFSBuildID)
	want := "FEFW-UNBURGER-Honorifics/exefs/" + voiceExeFSBuildIDFile + ".ips"
	if got != want {
		t.Fatalf("install path = %q, want %q", got, want)
	}
	// The stem must be the build id in the spelling the runtime reports for
	// the module; the id it printed for the main module is upper-case hex.
	base := filepath.Base(got)
	if strings.TrimSuffix(base, ".ips") != voiceExeFSBuildIDFile {
		t.Fatalf("patch filename %q does not carry the reported build id %q", base, voiceExeFSBuildIDFile)
	}
	if voiceExeFSBuildIDFile != strings.ToUpper(voiceExeFSBuildID) {
		t.Fatalf("reported build id %q is not the upper-case form of %q", voiceExeFSBuildIDFile, voiceExeFSBuildID)
	}
	stem := strings.TrimSuffix(base, ".ips")
	if len(stem)%2 != 0 {
		t.Fatalf("unexpected odd-length build id filename %q", base)
	}
	if _, err := hex.DecodeString(stem); err != nil {
		t.Fatalf("build id filename is not hex: %v", err)
	}
	if filepath.Ext(base) != ".ips" {
		t.Fatalf("patch filename extension = %q, want .ips", filepath.Ext(base))
	}
	// The patch must live inside the mod folder, next to its romfs layer. A
	// detached loader root is what made the earlier delivery invisible.
	if !strings.HasPrefix(got, modRoot+"/exefs/") {
		t.Fatalf("install path %q is not inside the mod folder's exefs layer", got)
	}
	for _, detached := range []string{"atmosphere/", "ns2jb-modloader/"} {
		if strings.HasPrefix(got, detached) {
			t.Fatalf("install path %q uses the detached root %q", got, detached)
		}
	}
}

func TestVoiceExeFSIPSOffsetsMatchDecompressedImage(t *testing.T) {
	patch := buildVoiceExeFSIPS(voiceExeFSReplacements)
	image := make([]byte, voiceExeFSTextSize)
	for _, r := range voiceExeFSReplacements {
		copy(image[r.vaddr:], r.original[:])
		// An adjacent guard proves the 4-byte write does not spill.
		image[r.vaddr-1] = 0xa5
		image[r.vaddr+4] = 0x5a
	}
	p := 5
	for p < len(patch) {
		if bytes.Equal(patch[p:p+4], []byte("EEOF")) {
			break
		}
		off := binary.BigEndian.Uint32(patch[p : p+4])
		n := int(binary.BigEndian.Uint16(patch[p+4 : p+6]))
		p += 6
		// The loader subtracts the 0x100-byte NSO header. With
		// text_memory_offset == 0 the result is the virtual address, which is
		// also the decompressed .text file offset.
		decoded := int(off) - voiceExeFSUncompressedOff
		if decoded < 0 || decoded+4 > len(image) {
			t.Fatalf("IPS offset 0x%x maps outside the decompressed .text", off)
		}
		copy(image[decoded:], patch[p:p+n])
		p += n
	}
	for _, r := range voiceExeFSReplacements {
		if got := image[r.vaddr : r.vaddr+4]; !bytes.Equal(got, r.repl[:]) {
			t.Fatalf("%s: decompressed image = %x, want %x", r.name, got, r.repl[:])
		}
		if image[r.vaddr-1] != 0xa5 || image[r.vaddr+4] != 0x5a {
			t.Fatalf("%s clobbered adjacent decompressed bytes", r.name)
		}
	}
}

func TestVoiceExeFSFileSetArchive(t *testing.T) {
	data := buildVoiceExeFSIPS(voiceExeFSReplacements)
	install := voiceExeFSInstallPath(PatchModDir(EditionHonorifics), voiceExeFSBuildID)
	files := map[string][]byte{install: data}
	archive, err := buildFileSetArchive(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyFileSetArchive(archive, files); err != nil {
		t.Fatalf("archive verification: %v", err)
	}
	// A missing entry must fail.
	if err := verifyFileSetArchive(archive, map[string][]byte{}); err == nil {
		t.Fatal("archive with a missing entry was accepted")
	}
	// A file delivered under a detached root must not be accepted in place of
	// the mod-folder entry.
	detached := "atmosphere/exefs_patches/FEFW-UNBURGER/" + voiceExeFSBuildID + ".ips"
	if err := verifyFileSetArchive(archive, map[string][]byte{detached: data}); err == nil {
		t.Fatal("archive with a detached loader path was accepted")
	}
	// A changed payload must fail.
	changed := buildVoiceExeFSIPS(voiceExeFSReplacements)
	changed[len(changed)-5] ^= 0xff
	if err := verifyFileSetArchive(archive, map[string][]byte{install: changed}); err == nil {
		t.Fatal("archive with changed bytes was accepted")
	}
}

// TestVoiceExeFSModTreeScenario mirrors the mod layout a runtime boot uses: the
// mod folder supplies a romfs layer and the executable patch is consumed by its
// build-id file name from the same folder's exefs layer. It is a synthetic
// equivalent; no loader log text is stored here.
func TestVoiceExeFSModTreeScenario(t *testing.T) {
	modsRoot := t.TempDir()
	modRoot := PatchModDir(EditionHonorifics)
	// The text layer that the runtime already loads.
	romfs := filepath.Join(modsRoot, modRoot, "romfs", "Msg", "USen")
	if err := os.MkdirAll(romfs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(romfs, "Synthetic.msbt"), []byte("synthetic"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Publish the patch file set exactly as the build does.
	data := buildVoiceExeFSIPS(voiceExeFSReplacements)
	install := voiceExeFSInstallPath(modRoot, voiceExeFSBuildID)
	if !strings.HasPrefix(install, modRoot+"/exefs/") {
		t.Fatalf("patch path %q is not a sibling of the romfs layer", install)
	}
	full := filepath.Join(modsRoot, filepath.FromSlash(install))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}

	// The runtime reports the module build id and looks the patch up by that
	// exact stem in the exefs layer of every mod folder.
	exefsDir := filepath.Join(modsRoot, modRoot, "exefs")
	entries, err := os.ReadDir(exefsDir)
	if err != nil {
		t.Fatal(err)
	}
	var matches []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.TrimSuffix(e.Name(), ".ips") == voiceExeFSBuildIDFile {
			matches = append(matches, e.Name())
		}
	}
	if len(matches) != 1 || matches[0] != voiceExeFSBuildIDFile+".ips" {
		t.Fatalf("build-id lookup found %v, want exactly %q", matches, voiceExeFSBuildIDFile+".ips")
	}

	// Apply the found patch to the decompressed module image: the patch file
	// carries the 0x100-byte header in its offsets, so the mapped offset is
	// offset-0x100.
	image := make([]byte, voiceExeFSUncompressedOff+voiceExeFSTextSize)
	for _, r := range voiceExeFSReplacements {
		copy(image[voiceExeFSUncompressedOff+r.vaddr:], r.original[:])
		image[voiceExeFSUncompressedOff+r.vaddr-1] = 0x11
		image[voiceExeFSUncompressedOff+r.vaddr+4] = 0x22
	}
	p := 5
	for p < len(data) {
		if bytes.Equal(data[p:p+4], []byte("EEOF")) {
			break
		}
		off := int(binary.BigEndian.Uint32(data[p : p+4]))
		n := int(binary.BigEndian.Uint16(data[p+4 : p+6]))
		p += 6
		if off < voiceExeFSUncompressedOff || off+n > len(image) {
			t.Fatalf("patch offset 0x%x lies outside the header-prefixed image", off)
		}
		copy(image[off:], data[p:p+n])
		p += n
	}
	for _, r := range voiceExeFSReplacements {
		at := voiceExeFSUncompressedOff + r.vaddr
		if got := image[at : at+4]; !bytes.Equal(got, r.repl[:]) {
			t.Fatalf("%s not patched in the module image: %x", r.name, got)
		}
		if image[at-1] != 0x11 || image[at+4] != 0x22 {
			t.Fatalf("%s clobbered adjacent module bytes", r.name)
		}
	}

	// The earlier delivery put the patch under detached loader roots. Those
	// are not part of this tree and must not reappear.
	for _, detached := range []string{"atmosphere", "ns2jb-modloader"} {
		if _, err := os.Stat(filepath.Join(modsRoot, detached)); !os.IsNotExist(err) {
			t.Fatalf("detached loader root %q was written", detached)
		}
	}
}

func TestVoiceExeFSWrongImageFailsClosedLive(t *testing.T) {
	if os.Getenv("FEFW_VOICE_LIVE") != "1" {
		t.Skip("set FEFW_VOICE_LIVE=1 to authenticate the private staged exefs/main")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, ".local", "_incoming", "fefw-original-sources", "exefs", "main")
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("private staged exefs/main missing: %v", err)
	}
	// Flip one byte in the compressed .text. The size stays identical, so the
	// builder must reject the image by hash before emitting a patch.
	corrupt := append([]byte(nil), data...)
	corrupt[voiceExeFSTextCompressedOff+1234] ^= 0xff
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "exefs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exefs", "main"), corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BuildVoiceExeFSPatch(Config{SourceRoot: dir}, PatchModDir(EditionHonorifics)); err == nil {
		t.Fatal("a modified exefs/main was accepted")
	}
}

func TestVoiceExeFSDecompressedOriginalWordsLive(t *testing.T) {
	if os.Getenv("FEFW_VOICE_LIVE") != "1" {
		t.Skip("set FEFW_VOICE_LIVE=1 to decompress and verify the private staged exefs/main")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(root, ".local", "_incoming", "fefw-original-sources", "exefs", "main")
	script := filepath.Join(root, ".local", "technical", "tools", "fefw-re-2026-11-21", "nso_extract.py")
	pylib := filepath.Join(root, ".local", "work", "undub", "pylib")
	for _, p := range []string{mainPath, script, pylib} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("live voice evidence prerequisite missing: %s: %v", p, err)
		}
	}
	out := t.TempDir()
	cmd := exec.Command("python3", script, mainPath, out)
	cmd.Env = append(os.Environ(), "PYTHONPATH="+pylib)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("decompress exefs/main: %v\n%s", err, combined)
	}
	text, err := os.ReadFile(filepath.Join(out, "text.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(text); hex.EncodeToString(got[:]) != voiceExeFSTextSHA256 {
		t.Fatalf("decompressed .text SHA-256 = %x, want %s", got, voiceExeFSTextSHA256)
	}
	// The header stores .text memory offset 0, so the recorded virtual
	// addresses are also the offsets into text.bin.
	raw, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatal(err)
	}
	textMem := binary.LittleEndian.Uint32(raw[0x14:0x18])
	if textMem != voiceExeFSTextMemoryOff {
		t.Fatalf(".text memory offset = 0x%x, want 0x%x", textMem, voiceExeFSTextMemoryOff)
	}
	for _, r := range voiceExeFSReplacements {
		if got := text[r.vaddr : r.vaddr+4]; !bytes.Equal(got, r.original[:]) {
			t.Fatalf("%s at decompressed offset 0x%x = %x, want original %x",
				r.name, r.vaddr, got, r.original[:])
		}
	}
}
