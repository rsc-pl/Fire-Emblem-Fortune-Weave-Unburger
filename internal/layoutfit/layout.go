package layoutfit

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
)

// TextPane is one text box found in a layout file. Layouts declare text panes
// as top-level sections or embed them inside a parts group (prt1); in both
// cases the pane carries the box size, font size and spacing used for drawing.
type TextPane struct {
	// Path is the pane's location inside the layout, for example "T_Title"
	// for a top-level pane or "L_Body/T_Txt" for a pane embedded in a parts
	// group. It is the key used to bind a message to an unlabelled pane.
	Path   string
	Name   string
	Group  string // enclosing prt1 name, empty for top-level panes
	Label  string // statically bound message label, may be empty
	Width  float64
	Height float64

	// DeclaredWidth/Height are the size stored on the pane itself.
	// OverrideWidth/Height come from the parts-group entry's basic info, which
	// the runtime applies when instantiating the part. Overridden reports
	// whether an override was present and non-zero.
	DeclaredWidth  float64
	DeclaredHeight float64
	OverrideWidth  float64
	OverrideHeight float64
	Overridden     bool

	FontName  string
	FontIndex uint16
	FontSizeX float64
	FontSizeY float64
	CharSpace float64
	LineSpace float64

	Origin     uint8
	LineAlign  uint8
	Flags      uint16
	MaxLength  uint32
	StaticText string
}

// PartMount records that a parts group instantiates another layout file. The
// group header carries the mounted layout's name after its part table; the
// mounted file is itself a template whose panes are drawn inside this group.
type PartMount struct {
	// Group is the parts-group name inside the mounting layout, for example
	// "L_Body" or "L_MenuItem00".
	Group string
	// Template is the name of the mounted layout, without its extension.
	Template string
}

// Layout is a parsed BFLYT file.
type Layout struct {
	Version uint32
	Fonts   []string
	Panes   []TextPane
	// Mounts lists the layouts this file instantiates through a parts group.
	// A widget defined in a separate file (for example
	// Common_TroopMenu_ItemName) is drawn only where some other layout mounts
	// it, so this is the static evidence that the template has a consumer.
	Mounts []PartMount
}

// TemplateConsumers inverts a set of layouts into template name to mounting
// layout names. A template with no entry has no parsed consumer: either the
// game builds it at runtime or the mount lives in an asset outside the parsed
// set, and either way a fit statement about that template alone does not prove
// that a player ever sees it. A layout that mounts the same template in several
// slots is listed once.
func TemplateConsumers(layouts []*Layout, names []string) map[string][]string {
	out := map[string][]string{}
	for i, l := range layouts {
		if i >= len(names) {
			break
		}
		seen := map[string]bool{}
		for _, m := range l.Mounts {
			if seen[m.Template] {
				continue
			}
			seen[m.Template] = true
			out[m.Template] = append(out[m.Template], names[i])
		}
	}
	return out
}

// partsGroupMount returns the template name a parts group mounts. The name is
// stored after the fixed group header and the part table: at 0x58, immediately
// past the last 0x28-byte part entry.
func partsGroupMount(data []byte, count int) string {
	off := 0x58 + count*0x28
	if off < 0 || off >= len(data) {
		return ""
	}
	name := cString(data[off:])
	if name == "" {
		return ""
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] >= 0x7F {
			return ""
		}
	}
	return name
}

// paneDataSize is the number of bytes a txt1 pane occupies after its
// eight-byte section header. The last field the parser reads (the label
// offset) ends at 0x7C, so the full pane must be present.
const paneDataSize = 0xA0

// ParseLayout parses a decompressed BFLYT file.
func ParseLayout(data []byte) (*Layout, error) {
	hdr, err := parseHeader(data, "FLYT")
	if err != nil {
		return nil, fmt.Errorf("layout: %w", err)
	}
	sections, err := splitSections(data, hdr)
	if err != nil {
		return nil, fmt.Errorf("layout: %w", err)
	}
	l := &Layout{Version: hdr.version}
	for i := range sections {
		if sections[i].magic == "fnl1" {
			fonts, err := parseFontList(sections[i].data)
			if err != nil {
				return nil, fmt.Errorf("layout: %w", err)
			}
			l.Fonts = fonts
		}
	}
	for i := range sections {
		s := &sections[i]
		switch s.magic {
		case "txt1":
			p, err := parseTextPane(s.data, 0, "", "")
			if err != nil {
				return nil, fmt.Errorf("layout: top-level pane: %w", err)
			}
			p.Path = p.Name
			l.attachFont(p)
			l.Panes = append(l.Panes, *p)
		case "prt1":
			if err := l.parseParts(s.data, ""); err != nil {
				return nil, fmt.Errorf("layout: parts group: %w", err)
			}
		}
	}
	return l, nil
}

func (l *Layout) attachFont(p *TextPane) {
	if int(p.FontIndex) < len(l.Fonts) {
		p.FontName = l.Fonts[p.FontIndex]
	}
}

// parseFontList decodes fnl1. Each entry is an offset relative to the start of
// the offset array (not to the section data), followed by the font path.
func parseFontList(data []byte) ([]string, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("fnl1 too short")
	}
	n := binary.LittleEndian.Uint32(data[0:4])
	if n > 1024 {
		return nil, fmt.Errorf("fnl1 declares %d fonts", n)
	}
	if 4+int(n)*4 > len(data) {
		return nil, fmt.Errorf("fnl1 font table out of range")
	}
	out := make([]string, 0, n)
	for i := 0; i < int(n); i++ {
		off := binary.LittleEndian.Uint32(data[4+i*4 : 8+i*4])
		pos := 4 + int(off)
		if pos < 0 || pos >= len(data) {
			return nil, fmt.Errorf("fnl1 font %d offset out of range", i)
		}
		end := strings.IndexByte(string(data[pos:]), 0)
		if end < 0 {
			end = len(data) - pos
		}
		out = append(out, string(data[pos:pos+end]))
	}
	return out, nil
}

// parseParts walks a prt1 section and appends every text pane it contains.
// Embedded pane and user-data offsets are measured from the section start
// including the eight-byte section header, while the optional basic-info
// offset is measured from the section data itself.
func (l *Layout) parseParts(data []byte, prefix string) error {
	if len(data) < 0x58 {
		return fmt.Errorf("prt1 section too short")
	}
	group := cString(data[4:28])
	count := binary.LittleEndian.Uint32(data[0x4C:0x50])
	if count > 4096 {
		return fmt.Errorf("prt1 %q declares %d parts", group, count)
	}
	if 0x58+int(count)*0x28 > len(data) {
		return fmt.Errorf("prt1 %q part table out of range", group)
	}
	path := joinPath(prefix, group)
	if mount := partsGroupMount(data, int(count)); mount != "" {
		l.Mounts = append(l.Mounts, PartMount{Group: path, Template: mount})
	}
	for i := 0; i < int(count); i++ {
		e := 0x58 + i*0x28
		name := cString(data[e : e+24])
		paneOffset := binary.LittleEndian.Uint32(data[e+0x1C : e+0x20])
		infoOffset := binary.LittleEndian.Uint32(data[e+0x24 : e+0x28])
		if paneOffset == 0 {
			continue
		}
		child := int(paneOffset) - 8
		if child < 0 || child+8 > len(data) {
			return fmt.Errorf("prt1 %q part %d pane offset 0x%x out of range", group, i, paneOffset)
		}
		kind := string(data[child : child+4])
		switch kind {
		case "txt1":
			p, err := parseTextPane(data, child+8, path, name)
			if err != nil {
				return fmt.Errorf("prt1 %q part %q: %w", group, name, err)
			}
			p.Path = joinPath(path, p.Name)
			if ow, oh, ok := partSize(data, infoOffset); ok {
				p.OverrideWidth, p.OverrideHeight, p.Overridden = ow, oh, true
				p.Width, p.Height = ow, oh
			}
			l.attachFont(p)
			l.Panes = append(l.Panes, *p)
		case "prt1":
			// Nested parts groups are not used by the UI layouts this package
			// targets, and their offsets are relative to the outer section, so
			// they are skipped rather than decoded with the wrong base.
			continue
		}
	}
	return nil
}

// partSize decodes the size fields of a part's optional basic info. The block
// is 0x28 bytes: position (3f), rotation (3f), scale (2f), size (2f).
func partSize(data []byte, off uint32) (float64, float64, bool) {
	if off == 0 {
		return 0, 0, false
	}
	start := int(off)
	if start < 0 || start+0x28 > len(data) {
		return 0, 0, false
	}
	w := float64(math.Float32frombits(binary.LittleEndian.Uint32(data[start+0x20 : start+0x24])))
	h := float64(math.Float32frombits(binary.LittleEndian.Uint32(data[start+0x24 : start+0x28])))
	if w <= 0 || h <= 0 || math.IsNaN(w) || math.IsNaN(h) {
		return 0, 0, false
	}
	return w, h, true
}

// parseTextPane decodes a txt1 pane whose data starts at base. Offsets stored
// in the pane (text and label) are relative to the enclosing section start
// including the eight-byte section header, so eight is subtracted.
func parseTextPane(data []byte, base int, group, partName string) (*TextPane, error) {
	if base < 0 || base+paneDataSize > len(data) {
		return nil, fmt.Errorf("pane at 0x%x out of range", base)
	}
	p := &TextPane{
		Name:           cString(data[base+4 : base+28]),
		DeclaredWidth:  float64(f32(data, base+0x44)),
		DeclaredHeight: float64(f32(data, base+0x48)),
		MaxLength:      binary.LittleEndian.Uint32(data[base+0x4C : base+0x50]),
		FontIndex:      binary.LittleEndian.Uint16(data[base+0x52 : base+0x54]),
		Origin:         data[base+0x54],
		LineAlign:      data[base+0x55],
		Flags:          binary.LittleEndian.Uint16(data[base+0x56 : base+0x58]),
		FontSizeX:      float64(f32(data, base+0x68)),
		FontSizeY:      float64(f32(data, base+0x6C)),
		CharSpace:      float64(f32(data, base+0x70)),
		LineSpace:      float64(f32(data, base+0x74)),
		Group:          group,
	}
	p.Width, p.Height = p.DeclaredWidth, p.DeclaredHeight
	if p.Name == "" && partName != "" {
		p.Name = partName
	}
	if off := binary.LittleEndian.Uint32(data[base+0x78 : base+0x7C]); off != 0 {
		start := base - 8 + int(off)
		if start >= 0 && start < len(data) {
			p.Label = cString(data[start:])
		}
	}
	if off := binary.LittleEndian.Uint32(data[base+0x5C : base+0x60]); off != 0 {
		start := base - 8 + int(off)
		if start >= 0 && start < len(data) {
			p.StaticText = decodeUTF16(data[start:])
		}
	}
	if p.FontSizeX <= 0 {
		return nil, fmt.Errorf("pane %q has non-positive font size", p.Name)
	}
	return p, nil
}

func f32(data []byte, off int) float32 {
	return math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))
}

func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func decodeUTF16(b []byte) string {
	var sb strings.Builder
	for i := 0; i+1 < len(b); i += 2 {
		c := binary.LittleEndian.Uint16(b[i : i+2])
		if c == 0 {
			break
		}
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

func joinPath(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "/" + b
}

// header is the common eight-byte-prefixed container header shared by BFLYT
// and BFFNT files.
type header struct {
	magic        string
	headerSize   int
	version      uint32
	fileSize     uint32
	sectionCount uint32
}

type section struct {
	magic  string
	offset int
	size   uint32
	data   []byte
}

func parseHeader(data []byte, want string) (header, error) {
	var h header
	if len(data) < 0x14 {
		return h, fmt.Errorf("file shorter than 20-byte header")
	}
	h.magic = string(data[0:4])
	if h.magic != want {
		return h, fmt.Errorf("bad magic %q, want %q", h.magic, want)
	}
	if binary.LittleEndian.Uint16(data[4:6]) != 0xFEFF {
		return h, fmt.Errorf("unsupported byte order")
	}
	h.headerSize = int(binary.LittleEndian.Uint16(data[6:8]))
	h.version = binary.LittleEndian.Uint32(data[8:12])
	h.fileSize = binary.LittleEndian.Uint32(data[12:16])
	h.sectionCount = binary.LittleEndian.Uint32(data[16:20])
	if h.headerSize < 0x14 || h.headerSize > len(data) {
		return h, fmt.Errorf("implausible header size %d", h.headerSize)
	}
	if h.sectionCount > 65535 {
		return h, fmt.Errorf("implausible section count %d", h.sectionCount)
	}
	return h, nil
}

func splitSections(data []byte, h header) ([]section, error) {
	out := make([]section, 0, h.sectionCount)
	off := h.headerSize
	for i := 0; i < int(h.sectionCount); i++ {
		if off+8 > len(data) {
			return nil, fmt.Errorf("section %d header at 0x%x out of range", i, off)
		}
		size := binary.LittleEndian.Uint32(data[off+4 : off+8])
		if size < 8 || int(size) > len(data)-off {
			return nil, fmt.Errorf("section %d at 0x%x has invalid size %d", i, off, size)
		}
		out = append(out, section{
			magic:  string(data[off : off+4]),
			offset: off,
			size:   size,
			data:   data[off+8 : off+int(size)],
		})
		off += int(size)
	}
	return out, nil
}
