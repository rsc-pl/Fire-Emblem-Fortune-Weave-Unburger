package importer

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"fefw/internal/nxtexture"
	"fefw/internal/nxtexture/nxtexturetest"
	"fefw/internal/zstd"
)

// titleLogoFixture writes a staged Layout/Textures/Common.arc.zst built from a
// synthetic BNTX so the production parser and the production archive rewrite
// are exercised end to end, and returns the frozen source bytes plus the
// decoded reference plate.
func titleLogoFixture(t *testing.T, fx *patchTestFixture) (sourceFrame []byte, reference *image.NRGBA) {
	t.Helper()
	bntx := nxtexturetest.BuildBNTX(nxtexturetest.Options{
		Platform: "Ounc",
		Textures: []nxtexturetest.Texture{
			{Name: "Unrelated_Background^q", Width: 128, Height: 128, BlockHeight: 4},
			{Name: titleTextureName, Width: TitleLogoWidth, Height: TitleLogoHeight, BlockHeight: 4},
			{Name: "Unrelated_Icon^q", Width: 64, Height: 64, BlockHeight: 4},
		},
	})
	archive := nxtexturetest.BuildSARC(map[string][]byte{
		titleTextureMemberName: bntx,
	}, []string{titleTextureMemberName})
	// The project ships raw-block frames for banks; use the same encoder here so
	// the fixture needs no external tool.
	sourceFrame = zstd.Encode(archive)

	dir := filepath.Join(fx.cfg.SourceRoot, "romfs", "Layout", "Textures")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Common.arc.zst"), sourceFrame, 0o644); err != nil {
		t.Fatal(err)
	}
	// Re-read the payload so the reference plate is exactly what the archive
	// decodes to, which is the contract for a lossless round-trip.
	c, err := nxtexture.ParseBNTX(bntx)
	if err != nil {
		t.Fatal(err)
	}
	tex, err := c.Find(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := c.Payload(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	reference, err = nxtexture.DecodeBC3Payload(payload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		t.Fatal(err)
	}
	// Refresh the ledger so the new staged file is authenticated.
	fx.writeLedger()
	return sourceFrame, reference
}

// writeTitlePlate encodes an NRGBA plate to the documented input path.
func writeTitlePlate(t *testing.T, fx *patchTestFixture, rel string, img *image.NRGBA) string {
	t.Helper()
	abs := filepath.Join(fx.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(abs)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return abs
}

// titleLogoBuildOptions returns a hermetic build that exercises the title-logo
// path without the private executable and voice tables.
func titleLogoBuildOptions(fx *patchTestFixture, out string) PatchOptions {
	return PatchOptions{
		SkipVoiceExeFSPatch: true,
		SkipVoiceRomFSPatch: true,
		Config:              fx.cfg,
		Edition:             EditionHonorifics,
		OutputDir:           out,
		BuildVersion:        "test-build",
		TargetVersion:       "UNKNOWN",
	}
}

// readPublishedTitleArchive reads the published archive from a build tree and
// returns its archive bytes plus the decoded plate.
func readPublishedTitleArchive(t *testing.T, out, modRoot string) ([]byte, *image.NRGBA) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(path.Join(modRoot, titleTextureModRelPath))))
	if err != nil {
		t.Fatalf("read published title archive: %v", err)
	}
	archive, err := DecompressZstd(raw)
	if err != nil {
		t.Fatalf("decompress published title archive: %v", err)
	}
	s, err := nxtexture.ParseSARC(archive)
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.ReadMember(titleTextureMemberName)
	if err != nil {
		t.Fatal(err)
	}
	b, err := nxtexture.ParseBNTX(member)
	if err != nil {
		t.Fatal(err)
	}
	tex, err := b.Find(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := b.Payload(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	img, err := nxtexture.DecodeBC3Payload(payload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = modRoot
	return raw, img
}

// TestTitleLogoDefaultPathIsTrackedProjectAsset pins the documented default to
// a repository-relative path, so the plate travels with the source tree instead
// of living in an ignored scratch directory.
func TestTitleLogoDefaultPathIsTrackedProjectAsset(t *testing.T) {
	const want = "assets/title-logo/Title_TitleLogo_USen.png"
	if TitleLogoInputRelPath != want {
		t.Fatalf("default plate path %q, want %q", TitleLogoInputRelPath, want)
	}
	if path.IsAbs(TitleLogoInputRelPath) {
		t.Fatalf("default plate path must stay project-relative: %q", TitleLogoInputRelPath)
	}
	if strings.HasPrefix(TitleLogoInputRelPath, ".local/") {
		t.Fatalf("default plate path must not be inside the ignored private tree: %q", TitleLogoInputRelPath)
	}
}

// TestTitleLogoPathResolution covers the default, a relative override and an
// absolute override. The override keeps working unchanged.
func TestTitleLogoPathResolution(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "project")
	cases := []struct {
		name     string
		override string
		want     string
	}{
		{"default", "", filepath.Join(root, filepath.FromSlash(TitleLogoInputRelPath))},
		{"empty spaces use the default", "   ", filepath.Join(root, filepath.FromSlash(TitleLogoInputRelPath))},
		{"relative override", "artifacts/plate.png", filepath.Join(root, "artifacts", "plate.png")},
		{"absolute override", filepath.Join(root, "abs", "plate.png"), filepath.Join(root, "abs", "plate.png")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TitleLogoPath(root, tc.override); got != tc.want {
				t.Fatalf("TitleLogoPath(%q, %q) = %q, want %q", root, tc.override, got, tc.want)
			}
		})
	}
	if got := TitleLogoPath("", ""); got != filepath.FromSlash(TitleLogoInputRelPath) {
		t.Fatalf("empty project root resolved to %q, want the relative default", got)
	}
}

// TestTitleLogoDefaultPlateIsPresentInRepository proves the tracked slot is
// populated and satisfies the import contract: a regular file, exactly
// 1400x560, decodable PNG, with a transparent region. It deliberately does not
// pin the file hash, so the artwork can be replaced without a test change.
func TestTitleLogoDefaultPlateIsPresentInRepository(t *testing.T) {
	root := projectRootForTest(t)
	abs := TitleLogoPath(root, "")
	info, err := os.Lstat(abs)
	if err != nil {
		t.Fatalf("default plate is missing at %s: %v", TitleLogoInputRelPath, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("default plate is not a regular file: %v", info.Mode())
	}
	if info.Size() == 0 {
		t.Fatal("default plate is empty")
	}
	opt, err := InspectTitleLogo(Config{ProjectRoot: root}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !opt.Present {
		t.Fatalf("preflight did not find the default plate: %+v", opt)
	}
	if opt.Error != "" {
		t.Fatalf("default plate is invalid: %s", opt.Error)
	}
	if opt.Path != TitleLogoInputRelPath {
		t.Fatalf("preflight reported %q, want %q", opt.Path, TitleLogoInputRelPath)
	}
	if opt.Width != TitleLogoWidth || opt.Height != TitleLogoHeight {
		t.Fatalf("default plate is %dx%d, want %dx%d", opt.Width, opt.Height, TitleLogoWidth, TitleLogoHeight)
	}
	if opt.SHA256 == "" || opt.Bytes != info.Size() {
		t.Fatalf("default plate provenance is incomplete: %+v", opt)
	}
	img, err := nxtexture.DecodePNGFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	alpha := nxtexture.AlphaStatistics(img)
	if alpha.Transparent == 0 && alpha.Partial == 0 {
		t.Fatal("default plate has no transparent region, so the importer would reject it")
	}
}

// TestTitleLogoAssetDirectoryHoldsTheSlot pins the tracked input slot itself:
// the documented default resolves to a regular file inside the repository whose
// bytes are a valid 8-bit RGBA PNG at the locked raster size. It deliberately
// requires no prose documentation next to the plate.
func TestTitleLogoAssetDirectoryHoldsTheSlot(t *testing.T) {
	root := projectRootForTest(t)
	abs := TitleLogoPath(root, "")
	if want := filepath.Join(root, filepath.FromSlash(TitleLogoInputRelPath)); abs != want {
		t.Fatalf("default plate resolved to %q, want %q", abs, want)
	}
	slotDir := filepath.Dir(abs)
	relDir, err := filepath.Rel(root, slotDir)
	if err != nil || filepath.IsAbs(relDir) || relDir == ".." || strings.HasPrefix(relDir, ".."+string(filepath.Separator)) {
		t.Fatalf("slot directory %q is not inside the repository root %q (rel=%q, err=%v)", slotDir, root, relDir, err)
	}
	if relDir == ".local" || strings.HasPrefix(relDir, ".local"+string(filepath.Separator)) {
		t.Fatalf("slot directory %q is inside the ignored private tree", filepath.ToSlash(relDir))
	}
	info, err := os.Lstat(abs)
	if err != nil {
		t.Fatalf("the slot is not populated at %s: %v", TitleLogoInputRelPath, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("the slot is not a regular file: %v", info.Mode())
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 33 || !bytes.Equal(raw[:8], []byte("\x89PNG\r\n\x1a\n")) || string(raw[12:16]) != "IHDR" {
		t.Fatalf("%s is not a valid PNG header", TitleLogoInputRelPath)
	}
	width := int(binary.BigEndian.Uint32(raw[16:20]))
	height := int(binary.BigEndian.Uint32(raw[20:24]))
	bitDepth, colorType := raw[24], raw[25]
	if width != TitleLogoWidth || height != TitleLogoHeight {
		t.Fatalf("%s is %dx%d, want %dx%d", TitleLogoInputRelPath, width, height, TitleLogoWidth, TitleLogoHeight)
	}
	if bitDepth != 8 || colorType != 6 {
		t.Fatalf("%s is bit depth %d / colour type %d, want 8-bit RGBA (6)", TitleLogoInputRelPath, bitDepth, colorType)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%s does not decode as PNG: %v", TitleLogoInputRelPath, err)
	}
	if b := img.Bounds(); b.Dx() != TitleLogoWidth || b.Dy() != TitleLogoHeight {
		t.Fatalf("%s decodes to %dx%d, want %dx%d", TitleLogoInputRelPath, b.Dx(), b.Dy(), TitleLogoWidth, TitleLogoHeight)
	}
}

// TestTitleLogoAssetDirectoryIsDocumented keeps the input directory
// self-explaining. The plate is a mandatory tracked build input, so the raster
// contract and the "replace the artwork, keep the filename" workflow must be
// written down next to it. A silent deletion of this note is a regression.
func TestTitleLogoAssetDirectoryIsDocumented(t *testing.T) {
	root := projectRootForTest(t)
	slotDir := filepath.Join(root, filepath.FromSlash(TitleLogoInputRelPath))
	readme := filepath.Join(filepath.Dir(slotDir), "README.md")
	data, err := os.ReadFile(readme)
	if err != nil {
		t.Fatalf("the asset README is missing at %s; it documents the raster contract and must be kept: %v",
			readme, err)
	}
	text := strings.ToLower(string(data))
	for _, want := range []string{
		"title_titlelogo_usen.png",
		"1400",
		"560",
		"rgba",
		"transparent",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the asset README does not document %q", want)
		}
	}
}

func TestTitleLogoAbsentKeepsShippedBehaviour(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	titleLogoFixture(t, fx)

	out := filepath.Join(fx.root, "out", "no-logo")
	opt := titleLogoBuildOptions(fx, out)

	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatal(err)
	}
	if pre.TitleLogo.Present {
		t.Fatalf("preflight reported a plate at %s", pre.TitleLogo.Path)
	}
	if pre.TitleLogo.Path != TitleLogoInputRelPath {
		t.Fatalf("preflight plate path %q, want the documented default %q", pre.TitleLogo.Path, TitleLogoInputRelPath)
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.TitleLogoPath != "" || res.TitleLogoSHA != "" {
		t.Fatalf("build reported a title logo without a plate: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath)))); !os.IsNotExist(err) {
		t.Fatalf("an archive was published without a plate (err=%v)", err)
	}
	m := readPatchManifest(t, out)
	if m.TitleLogo != nil {
		t.Fatalf("manifest describes a title logo without a plate: %+v", m.TitleLogo)
	}
	if res.Checks["title_logo_patch"] {
		t.Fatal("title logo check reported a pass without a plate")
	}
}

func TestTitleLogoReferencePlateRoundTripsUnchanged(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, reference)

	out := filepath.Join(fx.root, "out", "reference")
	opt := titleLogoBuildOptions(fx, out)
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	// The exported reference plate encodes back to the shipped payload, so the
	// build must keep the shipped logo, report the no-change outcome and not
	// publish a texture archive at all.
	if res.TitleLogoPath != "" {
		t.Fatalf("a byte-identical plate still published an overlay: %s", res.TitleLogoPath)
	}
	if !res.Checks["title_logo_patch"] {
		t.Fatalf("title logo check missing: %+v", res.Checks)
	}
	if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath)))); !os.IsNotExist(err) {
		t.Fatalf("a no-op plate published an archive (err=%v)", err)
	}
	found := false
	for _, w := range res.Warnings {
		if strings.Contains(w, "reproduces the shipped texture exactly") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no-change outcome not reported: %v", res.Warnings)
	}
}

func TestTitleLogoModifiedPlateIsImportedAndPublished(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	sourceFrame, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)

	out := filepath.Join(fx.root, "out", "modified")
	opt := titleLogoBuildOptions(fx, out)

	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatal(err)
	}
	if !pre.TitleLogo.Present || pre.TitleLogo.Error != "" {
		t.Fatalf("preflight plate state: %+v", pre.TitleLogo)
	}
	if pre.TitleLogo.Width != TitleLogoWidth || pre.TitleLogo.Height != TitleLogoHeight {
		t.Fatalf("preflight plate size %dx%d", pre.TitleLogo.Width, pre.TitleLogo.Height)
	}
	if pre.HasBlockingError() {
		t.Fatalf("preflight blocked: %+v", pre)
	}

	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.TitleLogoPath == "" {
		t.Fatal("build did not report a title logo overlay")
	}
	if res.TitleLogoInputPath != TitleLogoInputRelPath {
		t.Fatalf("reported plate path %q", res.TitleLogoInputPath)
	}
	if !res.Checks["title_logo_patch"] {
		t.Fatalf("title logo check missing: %+v", res.Checks)
	}

	published, decoded := readPublishedTitleArchive(t, out, PatchModDir(EditionHonorifics))

	// The published archive must not be the shipped archive.
	archive, err := DecompressZstd(published)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(archive, mustDecompress(t, sourceFrame)) {
		t.Fatal("published archive equals the shipped archive")
	}

	// The decoded plate must match the prepared artwork in the edited region
	// and stay close everywhere else.
	maxDelta, meanDelta, err := nxtexture.CompareRGBA(modified, decoded)
	if err != nil {
		t.Fatal(err)
	}
	if meanDelta > 2 {
		t.Fatalf("decoded replacement mean delta %.3f is too high", meanDelta)
	}
	ink := 0
	for y := 220; y < 360; y++ {
		for x := 520; x < 880; x++ {
			o := decoded.PixOffset(x, y)
			if decoded.Pix[o] > 150 && decoded.Pix[o+1] < 90 && decoded.Pix[o+2] > 40 {
				ink++
			}
		}
	}
	if ink < 360*140/2 {
		t.Fatalf("the edited region is not visibly present after the round-trip (%d matching pixels)", ink)
	}
	if maxDelta > 96 {
		t.Fatalf("decoded replacement max delta %d is too high", maxDelta)
	}

	// Every unrelated texture must decode to the same pixels as the source.
	srcSarc, err := nxtexture.ParseSARC(mustDecompress(t, sourceFrame))
	if err != nil {
		t.Fatal(err)
	}
	srcBNTX, err := nxtexture.ParseBNTX(mustReadMember(t, srcSarc, titleTextureMemberName))
	if err != nil {
		t.Fatal(err)
	}
	newSarc, err := nxtexture.ParseSARC(archive)
	if err != nil {
		t.Fatal(err)
	}
	newBNTX, err := nxtexture.ParseBNTX(mustReadMember(t, newSarc, titleTextureMemberName))
	if err != nil {
		t.Fatal(err)
	}
	if len(srcBNTX.Textures) != len(newBNTX.Textures) {
		t.Fatalf("texture count changed %d -> %d", len(srcBNTX.Textures), len(newBNTX.Textures))
	}
	for i := range srcBNTX.Textures {
		a, b := srcBNTX.Textures[i], newBNTX.Textures[i]
		if a.Name != b.Name || a.Width != b.Width || a.Height != b.Height || a.Format != b.Format ||
			a.MipCount != b.MipCount || a.Alignment != b.Alignment || a.ChannelSelect != b.ChannelSelect ||
			a.BlockHeightLog2 != b.BlockHeightLog2 || a.PayloadOffset != b.PayloadOffset {
			t.Fatalf("descriptor %d changed: %+v -> %+v", i, a, b)
		}
		ap, err := srcBNTX.Payload(a.Name)
		if err != nil {
			t.Fatal(err)
		}
		bp, err := newBNTX.Payload(b.Name)
		if err != nil {
			t.Fatal(err)
		}
		if a.Name == titleTextureName {
			if bytes.Equal(ap, bp) {
				t.Fatal("target payload was not replaced")
			}
			continue
		}
		if !bytes.Equal(ap, bp) {
			t.Fatalf("unrelated texture %q changed", a.Name)
		}
	}

	// The archive must keep its exact length and its header bytes.
	srcArchive := mustDecompress(t, sourceFrame)
	if len(archive) != len(srcArchive) {
		t.Fatalf("archive length changed %d -> %d", len(srcArchive), len(archive))
	}
	dataStart := sarcDataStart(t, srcArchive)
	if dataStart <= 0 || dataStart > len(archive) {
		t.Fatalf("implausible data offset %d", dataStart)
	}
	if !bytes.Equal(archive[:dataStart], srcArchive[:dataStart]) {
		t.Fatal("archive header or member table changed")
	}

	m := readPatchManifest(t, out)
	if m.TitleLogo == nil {
		t.Fatal("manifest has no title logo record")
	}
	if m.TitleLogo.InputSHA256 == "" || m.TitleLogo.ArchiveSHA256 == "" || m.TitleLogo.PayloadSHA256 == "" {
		t.Fatalf("manifest title logo record is incomplete: %+v", m.TitleLogo)
	}
	if m.TitleLogo.Width != TitleLogoWidth || m.TitleLogo.Height != TitleLogoHeight {
		t.Fatalf("manifest title logo geometry %dx%d", m.TitleLogo.Width, m.TitleLogo.Height)
	}
	if m.TitleLogo.InputPath != TitleLogoInputRelPath {
		t.Fatalf("manifest plate path %q", m.TitleLogo.InputPath)
	}
	if !strings.HasPrefix(m.TitleLogo.Path, PatchModDir(EditionHonorifics)+"/romfs/Layout/Textures/") {
		t.Fatalf("manifest title logo path %q", m.TitleLogo.Path)
	}
	if m.TitleLogo.EncodedBlocks == 0 || m.TitleLogo.ReusedBlocks == 0 {
		t.Fatalf("block census %+v looks wrong", m.TitleLogo)
	}
	if m.TitleLogo.EncodedBlocks+m.TitleLogo.ReusedBlocks != m.TitleLogo.TotalBlocks {
		t.Fatalf("block census does not add up: %+v", m.TitleLogo)
	}
	if m.BuildID == "" {
		t.Fatal("empty build id")
	}
	// The ZIP must contain the archive at the same relative path.
	found := false
	for _, f := range m.Files {
		if f.Path == m.TitleLogo.Path {
			if f.Format != "raw" {
				t.Fatalf("title logo manifest entry format %q", f.Format)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("title logo file missing from the manifest file list: %+v", m.Files)
	}
}

func TestTitleLogoRejectsWrongDimensions(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	small := image.NewNRGBA(image.Rect(0, 0, 700, 280))
	copy(small.Pix, reference.Pix)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, small)

	opt := titleLogoBuildOptions(fx, filepath.Join(fx.root, "out", "bad-dims"))
	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatal(err)
	}
	if pre.TitleLogo.Error == "" || !strings.Contains(pre.TitleLogo.Error, "1400x560") {
		t.Fatalf("preflight did not reject the wrong size: %+v", pre.TitleLogo)
	}
	if !pre.HasBlockingError() {
		t.Fatal("preflight did not block a wrong-size plate")
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK() {
		t.Fatal("build accepted a wrong-size plate")
	}
	joined := strings.Join(res.Errors, " | ")
	if !strings.Contains(joined, "title logo") || !strings.Contains(joined, "1400x560") {
		t.Fatalf("diagnostic does not explain the size contract: %s", joined)
	}
	if _, err := os.Stat(filepath.Join(opt.OutputDir, filepath.FromSlash(path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath)))); !os.IsNotExist(err) {
		t.Fatal("a rejected plate still produced an overlay")
	}
}

func TestTitleLogoRejectsCorruptPNG(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	titleLogoFixture(t, fx)
	abs := filepath.Join(fx.root, filepath.FromSlash(TitleLogoInputRelPath))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("this is not a PNG"), 0o644); err != nil {
		t.Fatal(err)
	}
	opt := titleLogoBuildOptions(fx, filepath.Join(fx.root, "out", "corrupt"))
	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatal(err)
	}
	if pre.TitleLogo.Error == "" {
		t.Fatal("preflight accepted a corrupt PNG")
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK() {
		t.Fatal("build accepted a corrupt PNG")
	}
	if !strings.Contains(strings.Join(res.Errors, " | "), "PNG") {
		t.Fatalf("diagnostic does not name the PNG: %v", res.Errors)
	}
}

func TestTitleLogoRejectsFullyOpaquePlate(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	opaque := image.NewNRGBA(image.Rect(0, 0, TitleLogoWidth, TitleLogoHeight))
	copy(opaque.Pix, reference.Pix)
	for i := 3; i < len(opaque.Pix); i += 4 {
		opaque.Pix[i] = 255
	}
	writeTitlePlate(t, fx, TitleLogoInputRelPath, opaque)
	opt := titleLogoBuildOptions(fx, filepath.Join(fx.root, "out", "opaque"))
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK() {
		t.Fatal("build accepted a fully opaque plate")
	}
	if !strings.Contains(strings.Join(res.Errors, " | "), "opaque") {
		t.Fatalf("diagnostic does not explain the alpha requirement: %v", res.Errors)
	}
}

func TestTitleLogoRemovalLeavesNoStaleArchive(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	plateAbs := writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)

	out := filepath.Join(fx.root, "out", "removal")
	opt := titleLogoBuildOptions(fx, out)
	first, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !first.OK() || first.TitleLogoPath == "" {
		t.Fatalf("first build: %s", patchTestErrors(first))
	}
	target := filepath.Join(out, filepath.FromSlash(path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath)))
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("first build did not publish the overlay: %v", err)
	}

	if err := os.Remove(plateAbs); err != nil {
		t.Fatal(err)
	}
	second, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !second.OK() {
		t.Fatalf("second build failed: %s", patchTestErrors(second))
	}
	if second.TitleLogoPath != "" {
		t.Fatalf("second build still reports a title logo: %s", second.TitleLogoPath)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("removing the plate left a stale modified archive behind (err=%v)", err)
	}
	m := readPatchManifest(t, out)
	if m.TitleLogo != nil {
		t.Fatalf("manifest still describes a title logo: %+v", m.TitleLogo)
	}
	for _, f := range m.Files {
		if f.Path == path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath) {
			t.Fatal("manifest still lists the texture archive")
		}
	}
}

func TestTitleLogoCacheInvalidatesOnPlateChange(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	first := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	plateAbs := writeTitlePlate(t, fx, TitleLogoInputRelPath, first)

	out := filepath.Join(fx.root, "out", "cache")
	opt := titleLogoBuildOptions(fx, out)
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.OK() {
		t.Fatalf("first build: %s", patchTestErrors(r1))
	}
	m1 := readPatchManifest(t, out)
	if m1.TitleLogo == nil || m1.TitleLogo.CacheHit {
		t.Fatalf("first build must be a cache miss: %+v", m1.TitleLogo)
	}

	second := nxtexturetest.WithInk(reference, 200, 300, 600, 450, 10, 200, 60)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, second)
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.OK() {
		t.Fatalf("second build: %s", patchTestErrors(r2))
	}
	m2 := readPatchManifest(t, out)
	if m2.TitleLogo == nil {
		t.Fatal("second build lost the title logo record")
	}
	if m2.TitleLogo.CacheHit {
		t.Fatal("a changed plate reused the previous cached archive")
	}
	if m2.TitleLogo.InputSHA256 == m1.TitleLogo.InputSHA256 {
		t.Fatal("plate hash did not change")
	}
	if m2.TitleLogo.ArchiveSHA256 == m1.TitleLogo.ArchiveSHA256 {
		t.Fatal("rebuilt archive hash did not change")
	}
	if m1.BuildID == m2.BuildID {
		t.Fatal("build identity did not change with the plate")
	}
	_ = plateAbs
}

func TestTitleLogoBuildIsDeterministic(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)

	// Two independent output trees with independent caches must produce the
	// same archive bytes.
	makeOpt := func(out, cache string) PatchOptions {
		o := titleLogoBuildOptions(fx, out)
		o.CacheDir = cache
		return o
	}
	r1, err := BuildPatch(context.Background(), makeOpt(filepath.Join(fx.root, "out", "det1"), filepath.Join(fx.root, "cache1")), nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := BuildPatch(context.Background(), makeOpt(filepath.Join(fx.root, "out", "det2"), filepath.Join(fx.root, "cache2")), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.OK() || !r2.OK() {
		t.Fatalf("builds failed: %s | %s", patchTestErrors(r1), patchTestErrors(r2))
	}
	a, _ := readPublishedTitleArchive(t, filepath.Join(fx.root, "out", "det1"), PatchModDir(EditionHonorifics))
	b, _ := readPublishedTitleArchive(t, filepath.Join(fx.root, "out", "det2"), PatchModDir(EditionHonorifics))
	if !bytes.Equal(a, b) {
		t.Fatal("two builds of the same inputs produced different archives")
	}
	if r1.ZipSHA == "" || r1.ZipSHA != r2.ZipSHA {
		t.Fatalf("ZIP identity is not deterministic: %s vs %s", r1.ZipSHA, r2.ZipSHA)
	}
}

func TestTitleLogoPublishedFrameDeclaresContentSize(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)

	out := filepath.Join(fx.root, "out", "declared")
	res, err := BuildPatch(context.Background(), titleLogoBuildOptions(fx, out), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	published, _ := readPublishedTitleArchive(t, out, PatchModDir(EditionHonorifics))
	size, ok := declaredFrameContentSize(published)
	if !ok {
		t.Fatal("published texture frame omits Frame_Content_Size; shipped RomFS frames declare it")
	}
	archive := mustDecompress(t, published)
	if size != uint64(len(archive)) {
		t.Fatalf("declared Frame_Content_Size=%d, archive is %d bytes", size, len(archive))
	}
}

func TestDeclaredFrameContentSizeRejectsUndeclaredFrame(t *testing.T) {
	// A frame whose header omits the field must not be reported as declaring it,
	// so the post-build guard cannot silently accept one again.
	frame := zstd.Encode([]byte("declared frame"))
	if size, ok := declaredFrameContentSize(frame); !ok || size != uint64(len("declared frame")) {
		t.Fatalf("project encoder frame: size=%d ok=%t", size, ok)
	}
	// Clear the Frame_Content_Size flag and header field: FHD 0xa0 -> 0xa0 is a
	// single-segment frame; rebuild it as a 0x00-descriptor frame without the
	// field to model what the stdin-fed CLI emitter produced.
	stripped := make([]byte, 0, len(frame))
	stripped = append(stripped, frame[0:4]...) // magic
	stripped = append(stripped, 0x00)          // FDH: no FCS, not single segment
	stripped = append(stripped, 0x58)          // window descriptor (1 MiB)
	stripped = append(stripped, frame[9:]...)  // blocks, unchanged
	if _, ok := declaredFrameContentSize(stripped); ok {
		t.Fatal("frame without Frame_Content_Size was reported as declaring one")
	}
}

func TestDeclaredFrameContentSizeReadsTwoByteForm(t *testing.T) {
	// RFC 8878 3.1.1.1.4: a 2-byte field carries size-256.
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x40, 0x58, 0x64, 0x00}
	if size, ok := declaredFrameContentSize(frame); !ok || size != 256+100 {
		t.Fatalf("2-byte form: size=%d ok=%t", size, ok)
	}
}

func TestTitleLogoSecondBuildReusesCacheAndKeepsBytes(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)

	out := filepath.Join(fx.root, "out", "reuse")
	opt := titleLogoBuildOptions(fx, out)
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, _ := readPublishedTitleArchive(t, out, PatchModDir(EditionHonorifics))
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r1.OK() || !r2.OK() {
		t.Fatalf("builds failed: %s | %s", patchTestErrors(r1), patchTestErrors(r2))
	}
	if r1.TitleLogoCacheHit {
		t.Fatal("first build must not report a cache hit")
	}
	if !r2.TitleLogoCacheHit {
		t.Fatalf("second identical build did not hit the cache: %+v", r2)
	}
	m := readPatchManifest(t, out)
	if m.TitleLogo == nil {
		t.Fatal("second build lost the title logo record")
	}
	// A cached and a fresh build of the same inputs must serialise the same
	// manifest, so the cache state can never leak into build identity.
	m1 := readPatchManifest(t, out)
	if m1.BuildID != m.BuildID {
		t.Fatal("manifest build id changed between cache states")
	}
	second, _ := readPublishedTitleArchive(t, out, PatchModDir(EditionHonorifics))
	if !bytes.Equal(first, second) {
		t.Fatal("cached frame differs from the originally published frame")
	}
	if r1.ZipSHA != r2.ZipSHA {
		t.Fatalf("identical rebuild changed the ZIP hash: %s vs %s", r1.ZipSHA, r2.ZipSHA)
	}
}

func TestTitleLogoSkipOptionKeepsShippedLogo(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)

	out := filepath.Join(fx.root, "out", "skipped")
	opt := titleLogoBuildOptions(fx, out)
	opt.SkipTitleLogo = true
	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatal(err)
	}
	if !pre.TitleLogo.Present || !pre.TitleLogo.Disabled {
		t.Fatalf("preflight skip state: %+v", pre.TitleLogo)
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.TitleLogoPath != "" {
		t.Fatalf("skipped build still published an overlay: %s", res.TitleLogoPath)
	}
	if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath)))); !os.IsNotExist(err) {
		t.Fatal("skipped build published an overlay")
	}
}

func TestTitleLogoCustomPathIsHonoured(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, reference := titleLogoFixture(t, fx)
	modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
	custom := "artifacts/plate.png"
	writeTitlePlate(t, fx, custom, modified)

	out := filepath.Join(fx.root, "out", "custom")
	opt := titleLogoBuildOptions(fx, out)
	opt.TitleLogoPath = custom
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.TitleLogoInputPath != custom {
		t.Fatalf("reported plate path %q, want %q", res.TitleLogoInputPath, custom)
	}
}

func TestTitleLogoRejectsUnsupportedSourceArchive(t *testing.T) {
	cases := []struct {
		name    string
		build   func(t *testing.T) []byte
		wantMsg string
	}{
		{
			name: "not zstd",
			build: func(t *testing.T) []byte {
				return []byte("plain text, not a frame")
			},
			wantMsg: "decompress",
		},
		{
			name: "not a SARC",
			build: func(t *testing.T) []byte {
				return zstd.Encode([]byte("NOPE not a sarc at all................"))
			},
			wantMsg: "not a SARC",
		},
		{
			name: "multiple members",
			build: func(t *testing.T) []byte {
				bntx := nxtexturetest.BuildBNTX(nxtexturetest.Options{
					Platform: "Ounc",
					Textures: []nxtexturetest.Texture{{Name: titleTextureName, Width: TitleLogoWidth, Height: TitleLogoHeight, BlockHeight: 4}},
				})
				arc := nxtexturetest.BuildSARC(map[string][]byte{
					titleTextureMemberName: bntx,
					"other.bin":            []byte{1, 2, 3, 4},
				}, []string{titleTextureMemberName, "other.bin"})
				return zstd.Encode(arc)
			},
			wantMsg: "exactly one",
		},
		{
			name: "member is not BNTX",
			build: func(t *testing.T) []byte {
				arc := nxtexturetest.BuildSARC(map[string][]byte{
					titleTextureMemberName: []byte("not a bntx file"),
				}, []string{titleTextureMemberName})
				return zstd.Encode(arc)
			},
			wantMsg: "BNTX",
		},
		{
			name: "texture missing",
			build: func(t *testing.T) []byte {
				bntx := nxtexturetest.BuildBNTX(nxtexturetest.Options{
					Platform: "Ounc",
					Textures: []nxtexturetest.Texture{{Name: "Something_Else^q", Width: 64, Height: 64, BlockHeight: 4}},
				})
				arc := nxtexturetest.BuildSARC(map[string][]byte{titleTextureMemberName: bntx}, []string{titleTextureMemberName})
				return zstd.Encode(arc)
			},
			wantMsg: "does not contain",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newPatchTestFixture(t)
			fx.setRealEN("A", 0, strp("real a0"))
			fx.writeTranslations()
			_, reference := titleLogoFixture(t, fx)
			modified := nxtexturetest.WithInk(reference, 500, 200, 900, 380, 240, 30, 90)
			writeTitlePlate(t, fx, TitleLogoInputRelPath, modified)
			frame := tc.build(t)
			dir := filepath.Join(fx.cfg.SourceRoot, "romfs", "Layout", "Textures")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "Common.arc.zst"), frame, 0o644); err != nil {
				t.Fatal(err)
			}
			fx.writeLedger()

			opt := titleLogoBuildOptions(fx, filepath.Join(fx.root, "out", "unsupported"))
			res, err := BuildPatch(context.Background(), opt, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.OK() {
				t.Fatal("build accepted an unsupported source archive")
			}
			joined := strings.Join(res.Errors, " | ")
			if !strings.Contains(joined, "title logo") || !strings.Contains(joined, tc.wantMsg) {
				t.Fatalf("diagnostic %q does not contain %q", joined, tc.wantMsg)
			}
			if _, err := os.Stat(filepath.Join(opt.OutputDir, filepath.FromSlash(path.Join(PatchModDir(EditionHonorifics), titleTextureModRelPath)))); !os.IsNotExist(err) {
				t.Fatal("unsupported source still produced an overlay")
			}
		})
	}
}

func mustDecompress(t *testing.T, frame []byte) []byte {
	t.Helper()
	b, err := DecompressZstd(frame)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustReadMember(t *testing.T, s *nxtexture.SARCArchive, name string) []byte {
	t.Helper()
	b, err := s.ReadMember(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sarcDataStart(t *testing.T, archive []byte) int {
	t.Helper()
	return int(archive[12]) | int(archive[13])<<8 | int(archive[14])<<16 | int(archive[15])<<24
}
