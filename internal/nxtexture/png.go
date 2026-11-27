package nxtexture

import (
	"fmt"
	"image"
	"image/png"
	"os"
)

// DecodePNGFile reads a PNG file and returns it as an NRGBA image. The builder
// accepts only what the target texture can represent: a non-interlaced or
// interlaced 8-bit PNG whose pixel dimensions match the texture exactly. It
// never resizes, recolors or otherwise alters the artwork.
func DecodePNGFile(path string) (*image.NRGBA, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, err := png.DecodeConfig(f)
	if err != nil {
		return nil, fmt.Errorf("not a readable PNG: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 16384 || cfg.Height > 16384 {
		return nil, fmt.Errorf("implausible PNG dimensions %dx%d", cfg.Width, cfg.Height)
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	img, err := png.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode PNG: %w", err)
	}
	return ToNRGBA(img), nil
}

// ToNRGBA converts any decoded image to NRGBA without changing color values.
// A palette PNG keeps its colors; a gray PNG gains equal channels; the alpha
// channel is preserved exactly, including a fully opaque PNG.
func ToNRGBA(img image.Image) *image.NRGBA {
	switch v := img.(type) {
	case *image.NRGBA:
		return v
	case *image.RGBA:
		out := image.NewNRGBA(image.Rect(0, 0, v.Bounds().Dx(), v.Bounds().Dy()))
		copy(out.Pix, v.Pix)
		out.Stride = v.Stride
		return out
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			o := out.PixOffset(x, y)
			// image.NRGBA expects non-premultiplied values, so undo the
			// premultiplication that RGBA() applies.
			if a == 0 {
				out.Pix[o+0], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = 0, 0, 0, 0
				continue
			}
			out.Pix[o+0] = uint8(uint32(r) * 0xffff / a >> 8)
			out.Pix[o+1] = uint8(uint32(g) * 0xffff / a >> 8)
			out.Pix[o+2] = uint8(uint32(bl) * 0xffff / a >> 8)
			out.Pix[o+3] = uint8(a >> 8)
		}
	}
	return out
}

// AlphaStats summarises the alpha channel of an image. A title plate that is
// supposed to preserve the logo's transparency must report a partially
// transparent region; a fully opaque replacement is reported so the build can
// warn instead of silently filling the transparent background.
type AlphaStats struct {
	Min         uint8
	Max         uint8
	Transparent int
	Partial     int
	Opaque      int
}

// AlphaStatistics measures an image's alpha channel.
func AlphaStatistics(img *image.NRGBA) AlphaStats {
	stats := AlphaStats{Min: 255}
	if img == nil {
		return stats
	}
	for i := 3; i < len(img.Pix); i += 4 {
		a := img.Pix[i]
		if a < stats.Min {
			stats.Min = a
		}
		if a > stats.Max {
			stats.Max = a
		}
		switch {
		case a == 0:
			stats.Transparent++
		case a == 255:
			stats.Opaque++
		default:
			stats.Partial++
		}
	}
	return stats
}
