// Package nxtexturetest builds synthetic NintendoWare containers for tests.
//
// The fixtures are structurally faithful: a real BNTX header and BRTI
// descriptors, really encoded BC3 block-linear payloads, and a real SARC with a
// valid SFAT/SFNT name table. That lets the production parsers be exercised
// against the same shapes the shipped archive has, without storing a game
// asset in the repository.
package nxtexturetest

import (
	"bytes"
	"encoding/binary"
	"image"

	"fefw/internal/nxtexture"
)

// Texture describes one synthetic BNTX texture.
type Texture struct {
	Name        string
	Width       int32
	Height      int32
	BlockHeight int
	// Pixels is the artwork. It must match Width x Height. A nil Pixels means a
	// deterministic gradient is generated.
	Pixels *image.NRGBA
}

// Options selects the archive layout a fixture builds.
type Options struct {
	Platform string
	Textures []Texture
}

// BuildBNTX produces a BNTX container holding every requested texture, each
// with a genuinely encoded block-linear BC3 payload.
func BuildBNTX(opt Options) []byte {
	const headerSize = 0x40
	table := headerSize
	descStart := table + 8*len(opt.Textures)
	type desc struct {
		off     int
		nameOff int
		mipOff  int
		payload int
		size    int
	}
	descs := make([]desc, len(opt.Textures))
	cursor := descStart
	for i := range opt.Textures {
		descs[i].off = cursor
		cursor += 0x80
	}
	for i, t := range opt.Textures {
		descs[i].nameOff = cursor
		cursor += 2 + len(t.Name)
	}
	for cursor%4 != 0 {
		cursor++
	}
	for i := range opt.Textures {
		descs[i].mipOff = cursor
		cursor += 8
	}
	linear := make([][]byte, len(opt.Textures))
	for i, t := range opt.Textures {
		img := t.Pixels
		if img == nil {
			img = Gradient(int(t.Width), int(t.Height))
		}
		blocks, err := nxtexture.EncodeBC3(img)
		if err != nil {
			panic(err)
		}
		payload, err := nxtexture.SwizzleBlocks(blocks, int(t.Width), int(t.Height), t.BlockHeight, true)
		if err != nil {
			panic(err)
		}
		linear[i] = payload
	}
	for cursor%512 != 0 {
		cursor++
	}
	for i := range opt.Textures {
		descs[i].payload = cursor
		descs[i].size = len(linear[i])
		cursor += len(linear[i])
		for cursor%512 != 0 {
			cursor++
		}
	}
	buf := make([]byte, cursor)
	copy(buf[0:4], "BNTX")
	binary.LittleEndian.PutUint32(buf[0x08:], 262401)
	copy(buf[0x20:0x24], opt.Platform)
	binary.LittleEndian.PutUint32(buf[0x24:], uint32(len(opt.Textures)))
	binary.LittleEndian.PutUint64(buf[0x28:], uint64(table))
	binary.LittleEndian.PutUint64(buf[0x30:], uint64(cursor))
	for i, t := range opt.Textures {
		binary.LittleEndian.PutUint64(buf[table+8*i:], uint64(descs[i].off))
		d := buf[descs[i].off:]
		copy(d[0:4], "BRTI")
		d[0x10], d[0x11] = 9, 2
		binary.LittleEndian.PutUint16(d[0x16:], 1)
		binary.LittleEndian.PutUint16(d[0x18:], 1)
		binary.LittleEndian.PutUint32(d[0x1c:], 0x1c06)
		binary.LittleEndian.PutUint32(d[0x20:], 0x21)
		binary.LittleEndian.PutUint32(d[0x24:], uint32(t.Width))
		binary.LittleEndian.PutUint32(d[0x28:], uint32(t.Height))
		binary.LittleEndian.PutUint32(d[0x2c:], 1)
		binary.LittleEndian.PutUint32(d[0x30:], 1)
		binary.LittleEndian.PutUint32(d[0x34:], uint32(t.BlockHeight))
		binary.LittleEndian.PutUint32(d[0x50:], uint32(descs[i].size))
		binary.LittleEndian.PutUint32(d[0x54:], 512)
		copy(d[0x58:0x5c], []byte{2, 3, 4, 5})
		d[0x5c] = 1
		binary.LittleEndian.PutUint64(d[0x60:], uint64(descs[i].nameOff))
		binary.LittleEndian.PutUint64(d[0x70:], uint64(descs[i].mipOff))
		binary.LittleEndian.PutUint16(buf[descs[i].nameOff:], uint16(len(t.Name)))
		copy(buf[descs[i].nameOff+2:], t.Name)
		binary.LittleEndian.PutUint64(buf[descs[i].mipOff:], uint64(descs[i].payload))
		copy(buf[descs[i].payload:], linear[i])
	}
	return buf
}

// BuildSARC wraps members in a little-endian SARC archive. The order slice
// fixes the member order so a test can compare exact bytes.
func BuildSARC(members map[string][]byte, order []string) []byte {
	const headerLen = 0x20
	type entry struct {
		name   string
		hash   uint32
		offset uint32
		size   uint32
	}
	var entries []entry
	var data []byte
	for _, name := range order {
		body, ok := members[name]
		if !ok {
			panic("missing member " + name)
		}
		for len(data)%8 != 0 {
			data = append(data, 0)
		}
		hash := uint32(0)
		for _, c := range []byte(name) {
			hash = (hash*0x65 + uint32(c)) & 0xffffffff
		}
		entries = append(entries, entry{name: name, hash: hash, offset: uint32(len(data)), size: uint32(len(body))})
		data = append(data, body...)
	}
	for len(data)%8 != 0 {
		data = append(data, 0)
	}
	sfat := headerLen
	nodesOff := sfat + 12
	sfnt := nodesOff + 16*len(entries)
	nameBlob := []byte{}
	nameIndex := map[string]int{}
	for _, e := range entries {
		nameIndex[e.name] = len(nameBlob) / 4
		nameBlob = append(nameBlob, []byte(e.name)...)
		for len(nameBlob)%4 != 0 {
			nameBlob = append(nameBlob, 0)
		}
	}
	nameTable := sfnt + 8
	dataOffset := nameTable + len(nameBlob)
	for dataOffset%64 != 0 {
		dataOffset++
	}
	total := dataOffset + len(data)
	out := make([]byte, total)
	copy(out[0:4], "SARC")
	binary.LittleEndian.PutUint16(out[4:], headerLen)
	binary.LittleEndian.PutUint16(out[6:], 0xFEFF)
	binary.LittleEndian.PutUint32(out[8:], uint32(total))
	binary.LittleEndian.PutUint32(out[12:], uint32(dataOffset))
	binary.LittleEndian.PutUint16(out[16:], 0x0100)
	copy(out[sfat:sfat+4], "SFAT")
	binary.LittleEndian.PutUint16(out[sfat+4:], uint16(nodesOff-sfat))
	binary.LittleEndian.PutUint16(out[sfat+6:], uint16(len(entries)))
	for i, e := range entries {
		node := nodesOff + 16*i
		binary.LittleEndian.PutUint32(out[node:], e.hash)
		binary.LittleEndian.PutUint32(out[node+4:], 0x01000000|uint32(nameIndex[e.name]))
		binary.LittleEndian.PutUint32(out[node+8:], e.offset)
		binary.LittleEndian.PutUint32(out[node+12:], e.offset+e.size)
	}
	copy(out[sfnt:sfnt+4], "SFNT")
	binary.LittleEndian.PutUint16(out[sfnt+4:], 8)
	copy(out[nameTable:], nameBlob)
	copy(out[dataOffset:], data)
	return out
}

// Gradient builds a deterministic RGBA plate with transparent background, a
// soft antialiased edge and flat regions exactly representable in RGB565.
func Gradient(width, height int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			a := uint8(0)
			if x > width/16 && x < width-width/16 && y > height/8 && y < height-height/8 {
				a = 255
			}
			r := uint8((x * 255) / (width - 1))
			g := uint8((y * 255) / (height - 1))
			b := uint8((x + y) % 256)
			if x >= width/3 && x < width/2 && y >= height/3 && y < height/2 {
				r, g, b, a = 16, 32, 48, 255
			}
			o := img.PixOffset(x, y)
			img.Pix[o+0], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = r, g, b, a
		}
	}
	return img
}

// WithInk copies img and paints a rectangle of a different color, which
// simulates a user-prepared modification while leaving the rest untouched.
func WithInk(img *image.NRGBA, x0, y0, x1, y1 int, r, g, b uint8) *image.NRGBA {
	out := image.NewNRGBA(img.Bounds())
	copy(out.Pix, img.Pix)
	for y := y0; y < y1 && y < out.Bounds().Dy(); y++ {
		for x := x0; x < x1 && x < out.Bounds().Dx(); x++ {
			o := out.PixOffset(x, y)
			out.Pix[o+0], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = r, g, b, 255
		}
	}
	return out
}

// Equal reports byte equality, provided as a convenience for callers.
func Equal(a, b []byte) bool { return bytes.Equal(a, b) }
