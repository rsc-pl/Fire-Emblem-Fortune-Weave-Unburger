package importer

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"fefw/internal/nxtexture"
	"fefw/internal/nxtexture/nxtexturetest"
)

// Real-archive integration test.
//
// It only runs when FEFW_TITLE_LOGO_ASSETS points at a directory that holds the
// decompressed exported reference plate (titlelogo_usen_sw2.png) and, next to
// it, raw/Title_TitleLogo_USen.bc3.swizzled.bin. The repository never stores
// either file. The test proves, against the really shipped 33 MB
// Layout/Textures archive, that:
//
//   - the reference plate round-trips to the exact shipped payload,
//   - a modified plate changes only the target payload, and every descriptor,
//     offset and unrelated texture stays byte-identical,
//   - the rebuilt archive decompresses to the rebuilt bytes.
func TestIntegrationRealTitleArchive(t *testing.T) {
	dir := os.Getenv("FEFW_TITLE_LOGO_ASSETS")
	if dir == "" {
		t.Skip("set FEFW_TITLE_LOGO_ASSETS to a directory with the exported plate and the raw payload")
	}
	reference, err := nxtexture.DecodePNGFile(filepath.Join(dir, "titlelogo_usen_sw2.png"))
	if err != nil {
		t.Fatal(err)
	}
	if reference.Bounds().Dx() != TitleLogoWidth || reference.Bounds().Dy() != TitleLogoHeight {
		t.Fatalf("reference plate is %v", reference.Bounds())
	}
	rawPayload, err := os.ReadFile(filepath.Join(dir, "raw", "Title_TitleLogo_USen.bc3.swizzled.bin"))
	if err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		SourceRoot:      filepath.Join(dir, "source"),
		TranslationsDir: filepath.Join(dir, "translations"),
		WorkDir:         filepath.Join(dir, "work"),
		EvidenceDir:     filepath.Join(dir, "evidence"),
		ReportsDir:      filepath.Join(dir, "reports"),
		ProjectRoot:     dir,
	}
	sourceFrame, err := os.ReadFile(filepath.Join(dir, "source", "romfs", "Layout", "Textures", "Common.arc.zst"))
	if err != nil {
		t.Skipf("staged original archive is not available: %v", err)
	}
	sourceArchive, err := DecompressZstd(sourceFrame)
	if err != nil {
		t.Fatal(err)
	}
	srcSARC, err := nxtexture.ParseSARC(sourceArchive)
	if err != nil {
		t.Fatal(err)
	}
	srcMember, err := srcSARC.ReadMember(titleTextureMemberName)
	if err != nil {
		t.Fatal(err)
	}
	srcBNTX, err := nxtexture.ParseBNTX(srcMember)
	if err != nil {
		t.Fatal(err)
	}
	tex, err := srcBNTX.Find(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	shippedPayload, err := srcBNTX.Payload(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(shippedPayload, rawPayload) {
		t.Fatal("the exported raw payload does not match the staged archive")
	}

	// 1. The exported reference plate must reproduce the shipped payload.
	linear, reused, encoded, err := nxtexture.EncodeBC3Reusing(reference, mustDeswizzle(t, shippedPayload, tex))
	if err != nil {
		t.Fatal(err)
	}
	if reused != 49000 || encoded != 0 {
		t.Fatalf("reference plate reuse census reused=%d encoded=%d, want 49000/0", reused, encoded)
	}
	reswizzled, err := nxtexture.SwizzleBlocks(linear, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(reswizzled, shippedPayload) {
		t.Fatal("re-swizzling the exported plate does not reproduce the shipped payload")
	}

	// 2. A modified plate must change only the target payload.
	// The edit region is aligned to whole 4x4 BC3 blocks, so every changed
	// block lies entirely inside it and every block outside must stay exact.
	modified := nxtexturetest.WithInk(reference, 400, 248, 1000, 420, 250, 40, 100)
	plateDir := filepath.Join(dir, "plate")
	if err := os.MkdirAll(plateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	platePath := filepath.Join(plateDir, "Title_TitleLogo_USen.png")
	if err := writePNG(platePath, modified); err != nil {
		t.Fatal(err)
	}
	// A fresh cache directory keeps this run independent of any earlier build.
	cacheDir := filepath.Join(dir, "cache-integration")
	record, frame, rebuilt, err := BuildTitleTexturePatch(context.Background(), cfg, "FEFW-UNBURGER-Honorifics", platePath, dir, cacheDir)
	if err != nil {
		t.Fatalf("build title patch: %v", err)
	}
	if record.NoChange {
		t.Fatal("a modified plate was reported as a no-op")
	}
	if frame == nil {
		t.Fatal("no frame was returned")
	}
	back, err := DecompressZstd(frame)
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt != nil && !bytes.Equal(back, rebuilt) {
		t.Fatal("the compressed frame does not decompress to the rebuilt archive")
	}
	newArchive := back
	if len(newArchive) != len(sourceArchive) {
		t.Fatalf("archive length changed %d -> %d", len(sourceArchive), len(newArchive))
	}
	newSARC, err := nxtexture.ParseSARC(newArchive)
	if err != nil {
		t.Fatal(err)
	}
	newMember, err := newSARC.ReadMember(titleTextureMemberName)
	if err != nil {
		t.Fatal(err)
	}
	newBNTX, err := nxtexture.ParseBNTX(newMember)
	if err != nil {
		t.Fatal(err)
	}
	if len(newBNTX.Textures) != len(srcBNTX.Textures) {
		t.Fatalf("texture count %d -> %d", len(srcBNTX.Textures), len(newBNTX.Textures))
	}
	changedTextures := 0
	for i := range srcBNTX.Textures {
		a, b := srcBNTX.Textures[i], newBNTX.Textures[i]
		if a.Name != b.Name || a.Width != b.Width || a.Height != b.Height || a.Format != b.Format ||
			a.MipCount != b.MipCount || a.Alignment != b.Alignment || a.ChannelSelect != b.ChannelSelect ||
			a.BlockHeightLog2 != b.BlockHeightLog2 || a.PayloadOffset != b.PayloadOffset {
			t.Fatalf("descriptor %d changed", i)
		}
		pa, err := srcBNTX.Payload(a.Name)
		if err != nil {
			t.Fatal(err)
		}
		pb, err := newBNTX.Payload(b.Name)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(pa, pb) {
			continue
		}
		changedTextures++
		if a.Name != titleTextureName {
			t.Fatalf("unrelated texture %q changed", a.Name)
		}
	}
	if changedTextures != 1 {
		t.Fatalf("changed %d textures, want exactly 1", changedTextures)
	}
	// Every byte outside the target payload must be identical.
	start, end := tex.PayloadOffset, tex.PayloadOffset+tex.ImageSize
	for i := 0; i < len(srcMember); i++ {
		if int64(i) >= start && int64(i) < end {
			continue
		}
		if srcMember[i] != newMember[i] {
			t.Fatalf("BNTX byte %d outside the target payload changed", i)
		}
	}
	decoded, err := nxtexture.DecodeBC3Payload(mustSwizzleBack(t, newBNTX, tex), int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		t.Fatal(err)
	}
	maxDelta, meanDelta, err := nxtexture.CompareRGBA(modified, decoded)
	if err != nil {
		t.Fatal(err)
	}
	if meanDelta > 2 {
		t.Fatalf("decoded replacement mean delta %.3f", meanDelta)
	}
	if maxDelta > 128 {
		t.Fatalf("decoded replacement max delta %d", maxDelta)
	}
	// The untouched background must decode exactly as before.
	before, err := nxtexture.DecodeBC3Payload(shippedPayload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		t.Fatal(err)
	}
	diffPixels := 0
	for y := 0; y < int(tex.Height); y++ {
		for x := 0; x < int(tex.Width); x++ {
			if x >= 400 && x < 1000 && y >= 248 && y < 420 {
				continue
			}
			o := before.PixOffset(x, y)
			q := decoded.PixOffset(x, y)
			if !bytes.Equal(before.Pix[o:o+4], decoded.Pix[q:q+4]) {
				diffPixels++
			}
		}
	}
	if diffPixels != 0 {
		t.Fatalf("%d pixels outside the edit changed", diffPixels)
	}
	t.Logf("reused=%d encoded=%d total=%d max=%d mean=%.3f archive=%d bytes frame=%d bytes",
		record.ReusedBlocks, record.EncodedBlocks, record.TotalBlocks, maxDelta, meanDelta, len(newArchive), len(frame))
}

func mustDeswizzle(t *testing.T, payload []byte, tex *nxtexture.BNTXTexture) []byte {
	t.Helper()
	b, err := nxtexture.DeswizzleBlocks(payload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustSwizzleBack(t *testing.T, bntx *nxtexture.BNTXContainer, tex *nxtexture.BNTXTexture) []byte {
	t.Helper()
	p, err := bntx.Payload(titleTextureName)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func writePNG(path string, img *image.NRGBA) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
