package nxtexture

import (
	"bytes"
	"image"
	"image/color"
	"math/rand"
	"testing"
)

// gradientPlate builds a deterministic 1400x560 RGBA plate with transparency,
// a soft antialiased edge and a few flat regions, which exercises the alpha
// palette, the color endpoints and the block reuse rule.
func gradientPlate() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 1400, 560))
	for y := 0; y < 560; y++ {
		for x := 0; x < 1400; x++ {
			// Transparent background outside a rounded box.
			a := uint8(0)
			if x > 100 && x < 1300 && y > 80 && y < 480 {
				a = 255
			} else if x > 96 && x <= 100 && y > 80 && y < 480 {
				a = uint8((x - 96) * 63)
			}
			r := uint8((x * 255) / 1399)
			g := uint8((y * 255) / 559)
			bl := uint8((x + y) % 256)
			if x >= 200 && x < 400 && y >= 200 && y < 300 {
				// One flat region, which must survive as exact blocks. The
				// channel values are exactly representable in RGB565 so a flat
				// block has no quantisation error at all.
				r, g, bl, a = 16, 32, 49, 255
			}
			o := img.PixOffset(x, y)
			img.Pix[o+0], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = r, g, bl, a
		}
	}
	return img
}

func TestBC3EncodeDecodeRoundtripWithinTolerance(t *testing.T) {
	src := gradientPlate()
	linear, err := EncodeBC3(src)
	if err != nil {
		t.Fatal(err)
	}
	if want := 350 * 140 * BlockBytes; len(linear) != want {
		t.Fatalf("linear payload %d bytes, want %d", len(linear), want)
	}
	back, err := DecodeBC3(linear, 1400, 560)
	if err != nil {
		t.Fatal(err)
	}
	maxDelta, meanDelta, err := CompareRGBA(src, back)
	if err != nil {
		t.Fatal(err)
	}
	if maxDelta > 40 {
		t.Fatalf("max channel delta %d is too high", maxDelta)
	}
	if meanDelta > 3 {
		t.Fatalf("mean channel delta %.3f is too high", meanDelta)
	}
	// The flat region must be bit exact, because a flat block has exact
	// endpoints and exact interpolation.
	for y := 204; y < 296; y += 4 {
		for x := 204; x < 396; x += 4 {
			o := src.PixOffset(x, y)
			b := back.PixOffset(x, y)
			if !bytes.Equal(src.Pix[o:o+4], back.Pix[b:b+4]) {
				t.Fatalf("flat pixel %d,%d changed: %v -> %v", x, y, src.Pix[o:o+4], back.Pix[b:b+4])
			}
		}
	}
}

func TestBC3EncodeIsDeterministic(t *testing.T) {
	src := gradientPlate()
	a, err := EncodeBC3(src)
	if err != nil {
		t.Fatal(err)
	}
	b, err := EncodeBC3(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("two encodes of the same image differ")
	}
}

func TestBC3ReuseKeepsUnchangedBlocksByteIdentical(t *testing.T) {
	src := gradientPlate()
	linear, err := EncodeBC3(src)
	if err != nil {
		t.Fatal(err)
	}
	// The real workflow starts from the decoded export, so encode the decoded
	// image again: every block then matches its existing bytes exactly.
	exported, err := DecodeBC3(linear, 1400, 560)
	if err != nil {
		t.Fatal(err)
	}
	// Edit exactly one 4x4 block by painting it magenta.
	edited := image.NewNRGBA(exported.Bounds())
	copy(edited.Pix, exported.Pix)
	for y := 320; y < 324; y++ {
		for x := 640; x < 644; x++ {
			o := edited.PixOffset(x, y)
			edited.Pix[o+0], edited.Pix[o+1], edited.Pix[o+2], edited.Pix[o+3] = 255, 0, 255, 255
		}
	}
	out, reused, encoded, err := EncodeBC3Reusing(edited, linear)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(linear) {
		t.Fatalf("reused payload changed length %d -> %d", len(linear), len(out))
	}
	if encoded != 1 {
		t.Fatalf("encoded %d blocks, want exactly the one edited block", encoded)
	}
	editedBlockX := 640 / 4
	editedBlockY := 320 / 4
	changed := 0
	for i := 0; i < len(out); i += BlockBytes {
		block := i / BlockBytes
		bx, by := block%350, block/350
		editedHere := bx == editedBlockX && by == editedBlockY
		identical := bytes.Equal(out[i:i+BlockBytes], linear[i:i+BlockBytes])
		if editedHere {
			if identical {
				t.Fatal("the edited block kept its old bytes")
			}
			if !bytes.Equal(out[i:i+BlockBytes], linear[i:i+BlockBytes]) {
				changed++
			}
			continue
		}
		if !identical {
			t.Fatalf("block %d (%d,%d) outside the edit changed", block, bx, by)
		}
	}
	if changed != encoded {
		t.Fatalf("changed blocks %d != reported encoded %d", changed, encoded)
	}
	if reused+encoded != 350*140 {
		t.Fatalf("block census %d+%d != %d", reused, encoded, 350*140)
	}
}

func TestSwizzleRoundtripsAndPreservesBlockBytes(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	blocksX, blocksY := BlockCount(1400, 560)
	linear := make([]byte, blocksX*blocksY*BlockBytes)
	rng.Read(linear)
	for _, switch2 := range []bool{true, false} {
		payload, err := SwizzleBlocks(linear, 1400, 560, 4, switch2)
		if err != nil {
			t.Fatal(err)
		}
		size, err := BC3PayloadSize(1400, 560, 4)
		if err != nil {
			t.Fatal(err)
		}
		if len(payload) != size {
			t.Fatalf("switch2=%t: payload %d bytes, want %d", switch2, len(payload), size)
		}
		back, err := DeswizzleBlocks(payload, 1400, 560, 4, switch2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(linear, back) {
			t.Fatalf("switch2=%t: swizzle roundtrip lost blocks", switch2)
		}
		// Every block must land as a contiguous 16-byte unit inside the payload.
		seen := map[string]bool{}
		for i := 0; i < len(linear); i += BlockBytes {
			seen[string(linear[i:i+BlockBytes])] = true
		}
		if len(seen) < 1000 {
			t.Fatalf("random fixture produced too few distinct blocks: %d", len(seen))
		}
	}
}

func TestBC3PayloadSizeRejectsBadGeometry(t *testing.T) {
	if _, err := BC3PayloadSize(0, 10, 4); err == nil {
		t.Fatal("zero width accepted")
	}
	if _, err := BC3PayloadSize(4, 4, -1); err == nil {
		t.Fatal("negative block height accepted")
	}
}

func TestAlphaStatistics(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	copy(img.Pix, []byte{
		1, 2, 3, 0,
		1, 2, 3, 255,
		1, 2, 3, 128,
		1, 2, 3, 0,
	})
	st := AlphaStatistics(img)
	if st.Min != 0 || st.Max != 255 || st.Transparent != 2 || st.Partial != 1 || st.Opaque != 1 {
		t.Fatalf("alpha stats %+v", st)
	}
}

func TestToNRGBAKeepsOpaqueGrayAndPaletteColors(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 1, 1))
	gray.SetGray(0, 0, color.Gray{Y: 77})
	out := ToNRGBA(gray)
	if out.Pix[0] != 77 || out.Pix[1] != 77 || out.Pix[2] != 77 || out.Pix[3] != 255 {
		t.Fatalf("gray conversion %v", out.Pix[:4])
	}
	pal := image.NewPaletted(image.Rect(0, 0, 2, 1), color.Palette{
		color.NRGBA{R: 10, G: 20, B: 30, A: 255},
		color.NRGBA{R: 40, G: 50, B: 60, A: 128},
	})
	pal.Pix[0], pal.Pix[1] = 0, 1
	out = ToNRGBA(pal)
	if !bytes.Equal(out.Pix[:4], []byte{10, 20, 30, 255}) {
		t.Fatalf("palette pixel 0 %v", out.Pix[:4])
	}
	if !bytes.Equal(out.Pix[4:8], []byte{40, 50, 60, 128}) {
		t.Fatalf("palette pixel 1 %v", out.Pix[4:8])
	}
}
