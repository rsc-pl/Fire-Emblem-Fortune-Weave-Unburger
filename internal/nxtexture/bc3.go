// Package nxtexture implements the small, self-contained subset of the
// NintendoWare texture containers that the patch builder needs in order to
// replace exactly one texture inside a shipped archive:
//
//   - BC3 (DXT5) block coding in both directions,
//   - the block-linear GOB address order used by block-linear tiled textures,
//   - BNTX texture tables and payload lookup,
//   - SARC archives with same-size member replacement.
//
// The package is deliberately narrow. It never creates a texture, never
// changes dimensions, format, mip count, alignment or channel selectors, and
// never reorders members; a caller can only substitute payload bytes that keep
// the original length.
package nxtexture

import (
	"fmt"
	"image"
)

// BC3 block geometry. One block is 16 bytes: two 8-bit alpha endpoints, six
// bytes of 3-bit alpha indices, two RGB565 color endpoints, four bytes of 2-bit
// color indices.
const (
	BlockDimension = 4
	BlockBytes     = 16
)

// BlockCount returns the number of BC3 blocks that cover an image. A dimension
// that is not a multiple of four still yields whole blocks because the shipped
// textures keep the padded block extent.
func BlockCount(width, height int) (blocksX, blocksY int) {
	return (width + BlockDimension - 1) / BlockDimension, (height + BlockDimension - 1) / BlockDimension
}

// BC3PayloadSize returns the number of payload bytes for a block-linear BC3
// texture with the given geometry and block-height-log2. This is the value a
// BRTI image_size field must carry.
func BC3PayloadSize(width, height, blockHeightLog2 int) (int, error) {
	if width <= 0 || height <= 0 {
		return 0, fmt.Errorf("invalid texture geometry %dx%d", width, height)
	}
	if blockHeightLog2 < 0 || blockHeightLog2 > 16 {
		return 0, fmt.Errorf("invalid block height log2 %d", blockHeightLog2)
	}
	blocksX, blocksY := BlockCount(width, height)
	blockHeight := 1 << blockHeightLog2
	pitchGobs := (blocksX*BlockBytes + 63) / 64
	slices := (blocksY + 8*blockHeight - 1) / (8 * blockHeight)
	return slices * 512 * blockHeight * pitchGobs, nil
}

// alphaPalette expands the eight alpha values of a BC3 block.
func alphaPalette(a0, a1 uint8) [8]uint8 {
	var pal [8]uint8
	pal[0], pal[1] = a0, a1
	if a0 > a1 {
		for i := 1; i <= 6; i++ {
			pal[i+1] = uint8(((7-i)*int(a0) + i*int(a1)) / 7)
		}
	} else {
		for i := 1; i <= 4; i++ {
			pal[i+1] = uint8(((5-i)*int(a0) + i*int(a1)) / 5)
		}
		pal[6] = 0
		pal[7] = 255
	}
	return pal
}

// expand565 converts a packed RGB565 color to its 8-bit components with the
// standard bit replication used by the hardware decoder.
func expand565(c uint16) [3]uint8 {
	r := uint8((c >> 11) & 0x1f)
	g := uint8((c >> 5) & 0x3f)
	b := uint8(c & 0x1f)
	return [3]uint8{(r << 3) | (r >> 2), (g << 2) | (g >> 4), (b << 3) | (b >> 2)}
}

// colorPalette expands the four colors of a BC3 block.
func colorPalette(c0, c1 uint16) [4][3]uint8 {
	var pal [4][3]uint8
	a, b := expand565(c0), expand565(c1)
	pal[0], pal[1] = a, b
	if c0 > c1 {
		for i := 0; i < 3; i++ {
			pal[2][i] = uint8((2*int(a[i]) + int(b[i])) / 3)
			pal[3][i] = uint8((int(a[i]) + 2*int(b[i])) / 3)
		}
	} else {
		for i := 0; i < 3; i++ {
			pal[2][i] = uint8((int(a[i]) + int(b[i])) / 2)
			pal[3][i] = 0
		}
	}
	return pal
}

// DecodeBC3 decodes a linear (already de-swizzled) BC3 block array.
func DecodeBC3(blocks []byte, width, height int) (*image.NRGBA, error) {
	blocksX, blocksY := BlockCount(width, height)
	if len(blocks) < blocksX*blocksY*BlockBytes {
		return nil, fmt.Errorf("BC3 payload is %d bytes, need %d for %dx%d", len(blocks), blocksX*blocksY*BlockBytes, width, height)
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	for by := 0; by < blocksY; by++ {
		for bx := 0; bx < blocksX; bx++ {
			block := blocks[(by*blocksX+bx)*BlockBytes : (by*blocksX+bx+1)*BlockBytes]
			alpha := alphaPalette(block[0], block[1])
			var alphaIdx uint64
			for i := 0; i < 6; i++ {
				alphaIdx |= uint64(block[2+i]) << (8 * i)
			}
			colors := colorPalette(uint16(block[8])|uint16(block[9])<<8, uint16(block[10])|uint16(block[11])<<8)
			var colorIdx uint32
			for i := 0; i < 4; i++ {
				colorIdx |= uint32(block[12+i]) << (8 * i)
			}
			for i := 0; i < 16; i++ {
				x := bx*BlockDimension + i%BlockDimension
				y := by*BlockDimension + i/BlockDimension
				if x >= width || y >= height {
					continue
				}
				c := colors[(colorIdx>>(2*uint(i)))&3]
				o := out.PixOffset(x, y)
				out.Pix[o+0] = c[0]
				out.Pix[o+1] = c[1]
				out.Pix[o+2] = c[2]
				out.Pix[o+3] = alpha[(alphaIdx>>(3*uint(i)))&7]
			}
		}
	}
	return out, nil
}

// pack565 converts an 8-bit color to RGB565 with rounding, so a packed value
// expands back as close as possible to the original.
func pack565(r, g, b uint8) uint16 {
	r5 := (uint16(r)*31 + 127) / 255
	g6 := (uint16(g)*63 + 127) / 255
	b5 := (uint16(b)*31 + 127) / 255
	return r5<<11 | g6<<5 | b5
}

func colorDistance(a, b [3]uint8) int {
	dr := int(a[0]) - int(b[0])
	dg := int(a[1]) - int(b[1])
	db := int(a[2]) - int(b[2])
	return dr*dr + dg*dg + db*db
}

func colorDistanceRGB(a [3]uint8, r, g, b int) int {
	dr := int(a[0]) - r
	dg := int(a[1]) - g
	db := int(a[2]) - b
	return dr*dr + dg*dg + db*db
}

// blockPixels gathers one 4x4 block; pixels outside the image replicate the
// nearest edge pixel so a padded block stays stable and deterministic.
func blockPixels(src *image.NRGBA, bx, by int) [16][4]uint8 {
	var px [16][4]uint8
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	for i := 0; i < 16; i++ {
		x := bx*BlockDimension + i%BlockDimension
		y := by*BlockDimension + i/BlockDimension
		if x >= w {
			x = w - 1
		}
		if y >= h {
			y = h - 1
		}
		o := src.PixOffset(x, y)
		copy(px[i][:], src.Pix[o:o+4])
	}
	return px
}

// encodeAlpha writes the eight-byte alpha part of one block.
func encodeAlpha(dst []byte, px [16][4]uint8) {
	minA, maxA := uint8(255), uint8(0)
	for i := 0; i < 16; i++ {
		a := px[i][3]
		if a < minA {
			minA = a
		}
		if a > maxA {
			maxA = a
		}
	}
	if minA == maxA {
		dst[0], dst[1] = minA, 0
		for i := 2; i < 8; i++ {
			dst[i] = 0
		}
		return
	}
	dst[0], dst[1] = maxA, minA
	pal := alphaPalette(maxA, minA)
	var idx uint64
	for i := 0; i < 16; i++ {
		best, bestDist := 0, 1<<30
		for k := 0; k < 8; k++ {
			d := int(px[i][3]) - int(pal[k])
			if d < 0 {
				d = -d
			}
			if d < bestDist {
				best, bestDist = k, d
			}
		}
		idx |= uint64(best) << (3 * uint(i))
	}
	for i := 0; i < 6; i++ {
		dst[2+i] = byte(idx >> (8 * uint(i)))
	}
}

// colorScore returns the total squared error of a palette against a block.
func colorScore(pal [4][3]uint8, px [16][4]uint8) int {
	total := 0
	for i := 0; i < 16; i++ {
		best := 1 << 30
		for k := 0; k < 4; k++ {
			if d := colorDistance(pal[k], [3]uint8{px[i][0], px[i][1], px[i][2]}); d < best {
				best = d
			}
		}
		total += best
	}
	return total
}

// encodeColor writes the eight-byte color part of one block.
//
// BC3 stores two RGB565 endpoints plus two interpolated colors, so a block with
// four very different colors cannot be represented exactly. Instead of letting
// one k-means pass converge to an arbitrary local minimum, several deterministic
// endpoint candidates (luminance extremes, the farthest pixel pair and the
// bounding-box diagonal) are scored and the best one wins; the winner is then
// refined once by re-fitting each endpoint to its nearest cluster, and the
// refinement is kept only when it scores better. All arithmetic is integer, so
// the result is bit-identical across runs and hosts.
func encodeColor(dst []byte, px [16][4]uint8) {
	type candidate struct{ c0, c1 uint16 }
	var candidates []candidate

	lum := func(p [4]uint8) int {
		return 299*int(p[0]) + 587*int(p[1]) + 114*int(p[2])
	}
	minLum, maxLum := 0, 0
	for i := 1; i < 16; i++ {
		if lum(px[i]) < lum(px[minLum]) {
			minLum = i
		}
		if lum(px[i]) > lum(px[maxLum]) {
			maxLum = i
		}
	}
	candidates = append(candidates, candidate{
		pack565(px[maxLum][0], px[maxLum][1], px[maxLum][2]),
		pack565(px[minLum][0], px[minLum][1], px[minLum][2]),
	})

	first := [3]uint8{px[0][0], px[0][1], px[0][2]}
	best, seedB := -1, 0
	for i := 0; i < 16; i++ {
		if d := colorDistance(first, [3]uint8{px[i][0], px[i][1], px[i][2]}); d > best {
			best, seedB = d, i
		}
	}
	candidates = append(candidates, candidate{
		pack565(px[0][0], px[0][1], px[0][2]),
		pack565(px[seedB][0], px[seedB][1], px[seedB][2]),
	})

	lo := [3]uint8{px[0][0], px[0][1], px[0][2]}
	hi := lo
	for i := 1; i < 16; i++ {
		for c := 0; c < 3; c++ {
			if px[i][c] < lo[c] {
				lo[c] = px[i][c]
			}
			if px[i][c] > hi[c] {
				hi[c] = px[i][c]
			}
		}
	}
	candidates = append(candidates, candidate{
		pack565(hi[0], hi[1], hi[2]),
		pack565(lo[0], lo[1], lo[2]),
	})

	normalise := func(c candidate) candidate {
		if c.c0 < c.c1 {
			c.c0, c.c1 = c.c1, c.c0
		}
		return c
	}

	bestC0, bestC1 := uint16(0), uint16(0)
	bestScore := -1
	for _, c := range candidates {
		c = normalise(c)
		score := colorScore(colorPalette(c.c0, c.c1), px)
		if bestScore < 0 || score < bestScore {
			bestC0, bestC1, bestScore = c.c0, c.c1, score
		}
	}

	refine := func(c0, c1 uint16) (uint16, uint16) {
		pal := colorPalette(c0, c1)
		var sum [2][3]int
		var count [2]int
		for i := 0; i < 16; i++ {
			bestIdx, bestDist := 0, 1<<30
			for k := 0; k < 4; k++ {
				if d := colorDistance(pal[k], [3]uint8{px[i][0], px[i][1], px[i][2]}); d < bestDist {
					bestIdx, bestDist = k, d
				}
			}
			// Indices 0 and 3 anchor endpoint 0; 1 and 2 anchor endpoint 1.
			cluster := 0
			if bestIdx == 1 || bestIdx == 2 {
				cluster = 1
			}
			sum[cluster][0] += int(px[i][0])
			sum[cluster][1] += int(px[i][1])
			sum[cluster][2] += int(px[i][2])
			count[cluster]++
		}
		n0, n1 := c0, c1
		if count[0] > 0 {
			n0 = pack565(uint8(sum[0][0]/count[0]), uint8(sum[0][1]/count[0]), uint8(sum[0][2]/count[0]))
		}
		if count[1] > 0 {
			n1 = pack565(uint8(sum[1][0]/count[1]), uint8(sum[1][1]/count[1]), uint8(sum[1][2]/count[1]))
		}
		return n0, n1
	}
	if rc0, rc1 := refine(bestC0, bestC1); true {
		r := normalise(candidate{rc0, rc1})
		if score := colorScore(colorPalette(r.c0, r.c1), px); score < bestScore {
			bestC0, bestC1, bestScore = r.c0, r.c1, score
		}
	}

	dst[0] = byte(bestC0)
	dst[1] = byte(bestC0 >> 8)
	dst[2] = byte(bestC1)
	dst[3] = byte(bestC1 >> 8)
	pal := colorPalette(bestC0, bestC1)
	var bits uint32
	for i := 0; i < 16; i++ {
		bestIdx, bestDist := 0, 1<<30
		for k := 0; k < 4; k++ {
			if d := colorDistance(pal[k], [3]uint8{px[i][0], px[i][1], px[i][2]}); d < bestDist {
				bestIdx, bestDist = k, d
			}
		}
		bits |= uint32(bestIdx) << (2 * uint(i))
	}
	for i := 0; i < 4; i++ {
		dst[4+i] = byte(bits >> (8 * uint(i)))
	}
}

// EncodeBC3 encodes an image as a linear BC3 block array.
func EncodeBC3(src *image.NRGBA) ([]byte, error) {
	if src == nil {
		return nil, fmt.Errorf("nil image")
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	blocksX, blocksY := BlockCount(w, h)
	out := make([]byte, blocksX*blocksY*BlockBytes)
	for by := 0; by < blocksY; by++ {
		for bx := 0; bx < blocksX; bx++ {
			px := blockPixels(src, bx, by)
			block := out[(by*blocksX+bx)*BlockBytes : (by*blocksX+bx+1)*BlockBytes]
			encodeAlpha(block[:8], px)
			encodeColor(block[8:], px)
		}
	}
	return out, nil
}

// EncodeBC3Reusing encodes an image but keeps every existing block whose
// decoded pixels already equal the requested pixels byte for byte. This is what
// makes an edit local: only blocks whose artwork changed are re-encoded, and
// every untouched block keeps its exact shipped bytes. It returns the payload
// and the number of reused and freshly encoded blocks.
func EncodeBC3Reusing(src *image.NRGBA, existing []byte) ([]byte, int, int, error) {
	if src == nil {
		return nil, 0, 0, fmt.Errorf("nil image")
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	blocksX, blocksY := BlockCount(w, h)
	if len(existing) != blocksX*blocksY*BlockBytes {
		return nil, 0, 0, fmt.Errorf("existing BC3 payload is %d bytes, need %d", len(existing), blocksX*blocksY*BlockBytes)
	}
	out := make([]byte, len(existing))
	reused, encoded := 0, 0
	for by := 0; by < blocksY; by++ {
		for bx := 0; bx < blocksX; bx++ {
			off := (by*blocksX + bx) * BlockBytes
			px := blockPixels(src, bx, by)
			if blockMatches(existing[off:off+BlockBytes], px) {
				copy(out[off:off+BlockBytes], existing[off:off+BlockBytes])
				reused++
				continue
			}
			encodeAlpha(out[off:off+8], px)
			encodeColor(out[off+8:off+16], px)
			encoded++
		}
	}
	return out, reused, encoded, nil
}

// blockMatches reports whether a BC3 block decodes exactly to the given pixels.
func blockMatches(block []byte, px [16][4]uint8) bool {
	alpha := alphaPalette(block[0], block[1])
	var alphaIdx uint64
	for i := 0; i < 6; i++ {
		alphaIdx |= uint64(block[2+i]) << (8 * i)
	}
	colors := colorPalette(uint16(block[8])|uint16(block[9])<<8, uint16(block[10])|uint16(block[11])<<8)
	var colorIdx uint32
	for i := 0; i < 4; i++ {
		colorIdx |= uint32(block[12+i]) << (8 * i)
	}
	for i := 0; i < 16; i++ {
		c := colors[(colorIdx>>(2*uint(i)))&3]
		if c[0] != px[i][0] || c[1] != px[i][1] || c[2] != px[i][2] {
			return false
		}
		if alpha[(alphaIdx>>(3*uint(i)))&7] != px[i][3] {
			return false
		}
	}
	return true
}

// DecodeBC3Payload is the block-linear counterpart of DecodeBC3: it
// de-swizzles the payload first. The caller supplies the GOB parameters that
// were read from the BRTI descriptor.
func DecodeBC3Payload(payload []byte, width, height, blockHeightLog2 int, switch2 bool) (*image.NRGBA, error) {
	linear, err := DeswizzleBlocks(payload, width, height, blockHeightLog2, switch2)
	if err != nil {
		return nil, err
	}
	return DecodeBC3(linear, width, height)
}

// CompareRGBA returns the maximum absolute per-channel difference and the mean
// absolute per-channel difference between two images of identical size.
func CompareRGBA(a, b *image.NRGBA) (maxDelta int, meanDelta float64, err error) {
	if a == nil || b == nil {
		return 0, 0, fmt.Errorf("nil image")
	}
	if a.Bounds() != b.Bounds() {
		return 0, 0, fmt.Errorf("image sizes differ: %v and %v", a.Bounds(), b.Bounds())
	}
	var total int64
	for i := range a.Pix {
		d := int(a.Pix[i]) - int(b.Pix[i])
		if d < 0 {
			d = -d
		}
		if d > maxDelta {
			maxDelta = d
		}
		total += int64(d)
	}
	return maxDelta, float64(total) / float64(len(a.Pix)), nil
}

var _ = colorDistanceRGB
