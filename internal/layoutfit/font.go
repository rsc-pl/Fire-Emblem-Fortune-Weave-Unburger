// Package layoutfit measures UI strings against the text boxes declared in
// binary layout files (BFLYT) using the glyph metrics of bitmap fonts (BFFNT).
//
// The package exists because a translation can be valid as text and still not
// fit the widget it is drawn in: text boxes have a fixed width and height, a
// font size, optional per-character spacing and explicit line breaks. Measuring
// those separately catches overflow that no length-in-characters check can.
package layoutfit

import (
	"encoding/binary"
	"fmt"
)

// Font is the measurable part of a BFFNT bitmap font: the glyph-to-advance
// table plus the character map needed to resolve a rune to a glyph.
type Font struct {
	Name string
	// Height is the font line height in font units, the divisor that scales a
	// glyph advance to layout pixels.
	Height uint8
	// Width is the maximum character width declared by the font.
	Width uint8
	// Ascent is the baseline position declared by the font.
	Ascent uint8
	// LineFeed is the vertical advance declared by the font.
	LineFeed uint16
	// DefaultAdvance is the width the engine uses for a rune the character map
	// cannot resolve. Measuring such a rune with it keeps the result an upper
	// bound instead of collapsing it to zero width.
	DefaultAdvance uint8

	advances map[uint16]uint8
	cmaps    []cmapBlock
	data     []byte
}

type cmapBlock struct {
	begin  uint32
	end    uint32
	method uint16
	data   uint32 // offset of the block payload inside the CMAP section
}

// ErrUnsupported reports a file that is well-formed but uses a feature this
// package does not support (for example a compressed glyph atlas).
var ErrUnsupported = fmt.Errorf("layoutfit: unsupported")

// ParseFont parses a decompressed BFFNT font file.
func ParseFont(data []byte) (*Font, error) {
	hdr, err := parseHeader(data, "FFNT")
	if err != nil {
		return nil, fmt.Errorf("font: %w", err)
	}
	sections, err := splitSections(data, hdr)
	if err != nil {
		return nil, fmt.Errorf("font: %w", err)
	}
	f := &Font{advances: map[uint16]uint8{}, data: data}

	var finf *section
	var cmap *section
	for i := range sections {
		s := &sections[i]
		switch s.magic {
		case "FINF":
			if finf == nil {
				finf = s
			}
		case "CMAP":
			if cmap == nil {
				cmap = s
			}
		case "CWDH":
			if err := f.addWidths(s); err != nil {
				return nil, fmt.Errorf("font: %w", err)
			}
		}
	}
	if finf == nil {
		return nil, fmt.Errorf("font: missing FINF section")
	}
	if len(finf.data) < 12 {
		return nil, fmt.Errorf("font: FINF section too short")
	}
	f.Height = finf.data[1]
	f.Width = finf.data[2]
	f.Ascent = finf.data[3]
	f.LineFeed = binary.LittleEndian.Uint16(finf.data[4:6])
	// FINF stores three fallback widths after the two u16 fields: default left
	// side bearing at +8, default glyph width at +9, default advance at +10,
	// then the encoding byte at +11. Only the advance affects line length, and
	// reading the left bearing instead yields zero for every shipped font,
	// which would measure an unmapped rune as zero width.
	f.DefaultAdvance = finf.data[10]
	if f.DefaultAdvance == 0 {
		// A font that leaves the advance empty still needs a non-zero
		// fallback, otherwise an unmapped rune silently disappears from the
		// measurement instead of being an upper bound.
		f.DefaultAdvance = f.Width
	}
	if f.Height == 0 {
		return nil, fmt.Errorf("font: FINF declares zero line height")
	}
	if cmap == nil {
		return nil, fmt.Errorf("font: missing CMAP section")
	}
	if err := f.addCMaps(cmap); err != nil {
		return nil, fmt.Errorf("font: %w", err)
	}
	return f, nil
}

// addWidths reads one CWDH block and follows its chain. The next-block field
// stores the offset of the following block plus its eight-byte section header,
// which is why eight is subtracted here.
func (f *Font) addWidths(s *section) error {
	next := s.offset
	for next != 0 {
		if next < 0 || next+0x10 > len(f.data) {
			return fmt.Errorf("CWDH block at 0x%x outside file", next)
		}
		start := binary.LittleEndian.Uint16(f.data[next+8 : next+10])
		end := binary.LittleEndian.Uint16(f.data[next+10 : next+12])
		link := binary.LittleEndian.Uint32(f.data[next+12 : next+16])
		if end < start {
			return fmt.Errorf("CWDH block at 0x%x has end %d below start %d", next, end, start)
		}
		count := int(end-start) + 1
		need := 0x10 + count*3
		if next+need > len(f.data) {
			return fmt.Errorf("CWDH block at 0x%x needs %d bytes, file has %d", next, need, len(f.data)-next)
		}
		for i := 0; i < count; i++ {
			// Each entry is (left side bearing int8, glyph width uint8,
			// horizontal advance uint8). Only the advance affects line length.
			adv := f.data[next+0x10+i*3+2]
			f.advances[start+uint16(i)] = adv
		}
		if link == 0 {
			return nil
		}
		n := int(link) - 8
		if n <= next {
			return fmt.Errorf("CWDH chain does not advance (0x%x -> 0x%x)", next, n)
		}
		next = n
	}
	return nil
}

// addCMaps reads the chained character-map blocks of a CMAP section.
func (f *Font) addCMaps(s *section) error {
	next := s.offset
	for i := 0; ; i++ {
		if i > 4096 {
			return fmt.Errorf("CMAP chain is implausibly long")
		}
		if next < 0 || next+0x18 > len(f.data) {
			return fmt.Errorf("CMAP block at 0x%x outside file", next)
		}
		begin := binary.LittleEndian.Uint32(f.data[next+8 : next+12])
		end := binary.LittleEndian.Uint32(f.data[next+12 : next+16])
		method := binary.LittleEndian.Uint16(f.data[next+16 : next+18])
		link := binary.LittleEndian.Uint32(f.data[next+20 : next+24])
		f.cmaps = append(f.cmaps, cmapBlock{begin: begin, end: end, method: method, data: uint32(next + 0x18)})
		if link == 0 {
			return nil
		}
		n := int(link) - 8
		if n <= next {
			return fmt.Errorf("CMAP chain does not advance (0x%x -> 0x%x)", next, n)
		}
		next = n
	}
}

// Glyph resolves a rune to a glyph index through the chained character maps.
func (f *Font) Glyph(r rune) (uint16, bool) {
	if r < 0 || r > 0xFFFF {
		return 0, false
	}
	cp := uint32(r)
	for _, c := range f.cmaps {
		if cp < c.begin || cp > c.end {
			continue
		}
		off := int(c.data)
		switch c.method {
		case 0:
			if off+2 > len(f.data) {
				return 0, false
			}
			base := binary.LittleEndian.Uint16(f.data[off : off+2])
			return base + uint16(cp-c.begin), true
		case 1:
			pos := off + int(cp-c.begin)*2
			if pos+2 > len(f.data) {
				return 0, false
			}
			return binary.LittleEndian.Uint16(f.data[pos : pos+2]), true
		case 2:
			// Sparse table: a u32 count followed by count entries of
			// (u32 code point, u32 glyph index). Reading the count as u16 and
			// each entry as u16/u16 pairs halves the stride and drops the high
			// half of every code point, which silently loses large parts of
			// the map.
			if off+4 > len(f.data) {
				return 0, false
			}
			n := int(binary.LittleEndian.Uint32(f.data[off : off+4]))
			pos := off + 4
			if n < 0 || pos+n*8 > len(f.data) {
				return 0, false
			}
			for i := 0; i < n; i++ {
				entry := pos + i*8
				if binary.LittleEndian.Uint32(f.data[entry:entry+4]) == cp {
					return binary.LittleEndian.Uint16(f.data[entry+4 : entry+6]), true
				}
			}
			return 0, false
		default:
			return 0, false
		}
	}
	return 0, false
}

// Advance returns the horizontal advance of a rune in font units. The second
// result is false when the font has no glyph for the rune; the caller can then
// report a missing glyph instead of silently approximating.
func (f *Font) Advance(r rune) (uint8, bool) {
	g, ok := f.Glyph(r)
	if !ok {
		if r == ' ' {
			return f.DefaultAdvance, true
		}
		return f.DefaultAdvance, false
	}
	a, ok := f.advances[g]
	if !ok {
		return f.DefaultAdvance, false
	}
	return a, true
}
