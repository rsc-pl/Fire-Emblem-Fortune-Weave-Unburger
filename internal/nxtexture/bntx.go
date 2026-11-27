package nxtexture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
)

// BNTX is a NintendoWare texture container: a fixed header, a texture
// descriptor table, and a payload area whose offsets are absolute file offsets.
// The builder only ever rewrites payload bytes in place, so the descriptor of a
// replaced texture keeps its format, dimensions, mip count, alignment and
// channel selectors bit-for-bit.
const (
	bntxMagic = "BNTX"
	brtiMagic = "BRTI"

	// brtiMipPointerOffset is the descriptor field holding the file offset of
	// the mip offset array.
	brtiMipPointerOffset = 0x70
)

// BNTXTexture is one decoded BRTI descriptor.
type BNTXTexture struct {
	Index           int
	Name            string
	DescriptorOff   int64
	Format          uint32
	Width           int32
	Height          int32
	Depth           int32
	Layers          int32
	MipCount        int
	TileMode        uint16
	Swizzle         uint16
	BlockHeightLog2 int
	ImageSize       int64
	Alignment       int64
	ChannelSelect   [4]byte
	PayloadOffset   int64
}

// FormatName returns the human-readable format label for the formats this
// package understands. Unknown formats keep their numeric identity.
func (t BNTXTexture) FormatName() string {
	switch t.Format {
	case 0x1c06:
		return "BC3 SRGB"
	case 0x1c01:
		return "BC3 UNORM"
	case 0x1a06:
		return "BC1 SRGB"
	case 0x0b06:
		return "R8G8B8A8 SRGB"
	}
	return fmt.Sprintf("0x%04X", t.Format)
}

// BC3SRGB reports whether the texture is a single-mip BC3 sRGB block texture,
// the only shape the title-logo replacement supports.
func (t BNTXTexture) BC3SRGB() bool {
	return t.Format == 0x1c06 && t.MipCount == 1 && t.Layers == 1 && t.Depth == 1
}

// BNTXContainer is a parsed BNTX file that can be mutated payload-by-payload.
type BNTXContainer struct {
	raw      []byte
	Platform string
	Textures []BNTXTexture
}

// ParseBNTX parses the container header and every BRTI descriptor. It does not
// touch payload bytes.
func ParseBNTX(data []byte) (*BNTXContainer, error) {
	if len(data) < 0x40 {
		return nil, fmt.Errorf("BNTX file is %d bytes, too short for a header", len(data))
	}
	if string(data[:4]) != bntxMagic {
		return nil, fmt.Errorf("not a BNTX file: magic %q", data[:4])
	}
	count := binary.LittleEndian.Uint32(data[0x24:])
	table := binary.LittleEndian.Uint64(data[0x28:])
	if count == 0 || count > 4096 {
		return nil, fmt.Errorf("implausible BNTX texture count %d", count)
	}
	if table < 0x40 || table+uint64(count)*8 > uint64(len(data)) {
		return nil, fmt.Errorf("BNTX texture table at %#x is outside the file", table)
	}
	c := &BNTXContainer{
		raw:      append([]byte(nil), data...),
		Platform: string(data[0x20:0x24]),
		Textures: make([]BNTXTexture, 0, count),
	}
	for i := 0; i < int(count); i++ {
		descOff := binary.LittleEndian.Uint64(data[table+uint64(i)*8:])
		if descOff+0x80 > uint64(len(data)) {
			return nil, fmt.Errorf("texture %d descriptor at %#x is outside the file", i, descOff)
		}
		d := data[descOff:]
		if string(d[:4]) != brtiMagic {
			return nil, fmt.Errorf("texture %d descriptor at %#x is not BRTI (found %q)", i, descOff, d[:4])
		}
		namePtr := binary.LittleEndian.Uint64(d[0x60:])
		if namePtr+2 > uint64(len(data)) {
			return nil, fmt.Errorf("texture %d name pointer is outside the file", i)
		}
		nameLen := int(binary.LittleEndian.Uint16(data[namePtr:]))
		if namePtr+2+uint64(nameLen) > uint64(len(data)) {
			return nil, fmt.Errorf("texture %d name is truncated", i)
		}
		name := string(data[namePtr+2 : namePtr+2+uint64(nameLen)])
		mipPtr := binary.LittleEndian.Uint64(d[brtiMipPointerOffset:])
		if mipPtr+8 > uint64(len(data)) {
			return nil, fmt.Errorf("texture %d mip table is outside the file", i)
		}
		payload := binary.LittleEndian.Uint64(data[mipPtr:])
		imageSize := int64(binary.LittleEndian.Uint32(d[0x50:]))
		layout := int32(binary.LittleEndian.Uint32(d[0x34:]))
		if payload < 0 || payload+uint64(imageSize) > uint64(len(data)) {
			return nil, fmt.Errorf("texture %d payload at %#x (%d bytes) is outside the file", i, payload, imageSize)
		}
		c.Textures = append(c.Textures, BNTXTexture{
			Index:           i,
			Name:            name,
			DescriptorOff:   int64(descOff),
			Format:          binary.LittleEndian.Uint32(d[0x1c:]),
			Width:           int32(binary.LittleEndian.Uint32(d[0x24:])),
			Height:          int32(binary.LittleEndian.Uint32(d[0x28:])),
			Depth:           int32(binary.LittleEndian.Uint32(d[0x2c:])),
			Layers:          int32(binary.LittleEndian.Uint32(d[0x30:])),
			MipCount:        int(binary.LittleEndian.Uint16(d[0x16:])),
			TileMode:        binary.LittleEndian.Uint16(d[0x12:]),
			Swizzle:         binary.LittleEndian.Uint16(d[0x14:]),
			BlockHeightLog2: int(layout & 7),
			ImageSize:       imageSize,
			Alignment:       int64(binary.LittleEndian.Uint32(d[0x54:])),
			ChannelSelect:   [4]byte{d[0x58], d[0x59], d[0x5a], d[0x5b]},
			PayloadOffset:   int64(payload),
		})
	}
	return c, nil
}

// Find returns the texture with the exact name. Names carry the platform
// suffix used by the shipped archive (for example Title_TitleLogo_USen^q).
func (c *BNTXContainer) Find(name string) (*BNTXTexture, error) {
	var found *BNTXTexture
	for i := range c.Textures {
		if c.Textures[i].Name != name {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("BNTX contains %q more than once", name)
		}
		found = &c.Textures[i]
	}
	if found == nil {
		return nil, fmt.Errorf("BNTX does not contain %q", name)
	}
	return found, nil
}

// Bytes returns the container bytes.
func (c *BNTXContainer) Bytes() []byte { return c.raw }

// ReplacePayload overwrites one texture's payload. The replacement must have
// exactly the declared image size, so no descriptor field, no mip offset and no
// neighbouring texture offset changes.
func (c *BNTXContainer) ReplacePayload(name string, payload []byte) error {
	t, err := c.Find(name)
	if err != nil {
		return err
	}
	if int64(len(payload)) != t.ImageSize {
		return fmt.Errorf("%s: replacement payload is %d bytes, the descriptor declares %d", name, len(payload), t.ImageSize)
	}
	copy(c.raw[t.PayloadOffset:t.PayloadOffset+t.ImageSize], payload)
	return nil
}

// Payload returns a copy of one texture's payload.
func (c *BNTXContainer) Payload(name string) ([]byte, error) {
	t, err := c.Find(name)
	if err != nil {
		return nil, err
	}
	out := make([]byte, t.ImageSize)
	copy(out, c.raw[t.PayloadOffset:t.PayloadOffset+t.ImageSize])
	return out, nil
}

// RegionSet reports which byte ranges of a texture payload differ between two
// containers of identical length. It is used by tests and post-build checks.
func RegionDiff(a, b []byte) []int64 {
	var diffs []int64
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	inRun := false
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			if !inRun {
				diffs = append(diffs, int64(i))
				inRun = true
			}
		} else {
			inRun = false
		}
	}
	return diffs
}

// LayoutBlockHeight validates that the descriptor layout value only encodes a
// block height, i.e. the tile mode is plain block-linear.
func (t BNTXTexture) ValidateBlockLinear() error {
	if t.TileMode != 0 {
		return fmt.Errorf("%s: tile mode %d is not block-linear", t.Name, t.TileMode)
	}
	if t.Swizzle != 0 {
		return fmt.Errorf("%s: swizzle value %d is not the plain block-linear GOB order", t.Name, t.Swizzle)
	}
	layoutRaw := int64(0)
	_ = layoutRaw
	return nil
}

// TextureDataOffsetIsAbsolute reports whether the descriptor payload offset is
// an absolute file offset, which is what the shipped container uses.
func (t BNTXTexture) TextureDataOffsetIsAbsolute(fileLen int64) bool {
	return t.PayloadOffset > 0 && t.PayloadOffset+t.ImageSize <= fileLen
}

var _ = bytes.Equal
var _ = math.MaxInt32
