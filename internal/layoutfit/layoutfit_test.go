package layoutfit

import (
	"encoding/binary"
	"math"
	"testing"

	"fefw/internal/msbt"
)

// --- fixture builders -------------------------------------------------------
//
// The fixtures are synthetic: no game or font data is stored in the workspace.
// They reproduce only the field layout the parsers read.

func put32(b []byte, off int, v uint32) { binary.LittleEndian.PutUint32(b[off:], v) }
func put16(b []byte, off int, v uint16) { binary.LittleEndian.PutUint16(b[off:], v) }
func putF32(b []byte, off int, v float32) {
	put32(b, off, math.Float32bits(v))
}

func container(magic string, version uint32, sections ...[]byte) []byte {
	size := 0x14
	for _, s := range sections {
		size += len(s)
	}
	out := make([]byte, size)
	copy(out, magic)
	put16(out, 4, 0xFEFF)
	put16(out, 6, 0x14)
	put32(out, 8, version)
	put32(out, 12, uint32(size))
	put32(out, 16, uint32(len(sections)))
	off := 0x14
	for _, s := range sections {
		copy(out[off:], s)
		off += len(s)
	}
	return out
}

func mkSection(magic string, data []byte) []byte {
	out := make([]byte, 8+len(data))
	copy(out, magic)
	put32(out, 4, uint32(len(out)))
	copy(out[8:], data)
	return out
}

// testAlphabet is the glyph order the fixture font maps: A..Z. 'A' is glyph 0.
const testAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// buildFont returns a two-section BFFNT with height 10, default advance 6 and
// the advances given for A..Z (missing entries use 5).
func buildFont(advances map[rune]uint8) []byte {
	finf := make([]byte, 0x18)
	finf[0] = 0
	finf[1] = 10       // line height
	finf[2] = 5        // baseline width hint
	finf[3] = 8        // ascent
	put16(finf, 4, 10) // line feed
	finf[8] = 0        // default left side bearing
	finf[9] = 5        // default glyph width
	finf[10] = 6       // default advance
	finf[11] = 1       // encoding

	const n = len(testAlphabet)
	cwdh := make([]byte, 0x10+n*3)
	put16(cwdh, 0, 0)           // start glyph
	put16(cwdh, 2, uint16(n-1)) // end glyph
	put32(cwdh, 4, 0)           // next block
	for i := 0; i < n; i++ {
		adv := uint8(5)
		if v, ok := advances[rune(testAlphabet[i])]; ok {
			adv = v
		}
		cwdh[8+i*3] = 0   // left bearing
		cwdh[8+i*3+1] = 4 // glyph width
		cwdh[8+i*3+2] = adv
	}

	cmap := make([]byte, 0x18+2)
	put32(cmap, 0, 'A')
	put32(cmap, 4, 'Z')
	put16(cmap, 8, 0) // method 0: contiguous glyph range
	put32(cmap, 12, 0)
	put16(cmap, 0x10, 0) // glyph of 'A'

	return container("FFNT", 0x00040000, mkSection("FINF", finf), mkSection("CWDH", cwdh), mkSection("CMAP", cmap))
}

func fontList(names ...string) []byte {
	var body []byte
	body = append(body, make([]byte, 4+4*len(names))...)
	put32(body, 0, uint32(len(names)))
	for i, n := range names {
		put32(body, 4+i*4, uint32(4*len(names)))
		body = append(body, n...)
		body = append(body, 0)
	}
	return mkSection("fnl1", body)
}

func buildTextPane(name string, width, height float32, fontIndex uint16, fontSize, charSpace, lineSpace float32, label string) []byte {
	data := make([]byte, 0xA0)
	copy(data[4:28], name)
	putF32(data, 0x44, width)
	putF32(data, 0x48, height)
	put16(data, 0x52, fontIndex)
	data[0x54] = 1 // origin
	putF32(data, 0x68, fontSize)
	putF32(data, 0x6C, 0)
	putF32(data, 0x70, charSpace)
	putF32(data, 0x74, lineSpace)
	if label != "" {
		off := len(data)
		data = append(data, label...)
		data = append(data, 0)
		put32(data, 0x78, uint32(8+off))
	}
	return mkSection("txt1", data)
}

func buildLayoutWithPart() []byte {
	const (
		childOff = 0x58 + 0x28 + 0x28 // after the part table and the basic info
		infoOff  = 0x58 + 0x28
	)
	child := buildTextPane("T_Txt", 100, 20, 0, 10, 0, 0, "")
	// section() wraps the pane in an eight-byte header. A prt1 stores the whole
	// child section, so the section header (and magic) is copied as well and
	// paneOffset points at the pane data just behind it.
	data := make([]byte, childOff)
	copy(data[4:28], "L_Body")
	put32(data, 0x4C, 1)
	copy(data[0x58:0x58+24], "T_Txt")
	put32(data, 0x58+0x1C, uint32(8+childOff))
	put32(data, 0x58+0x24, uint32(infoOff))
	putF32(data, infoOff+0x20, 40)
	putF32(data, infoOff+0x24, 20)
	data = append(data, child...)
	parts := mkSection("prt1", data)
	title := buildTextPane("T_Title", 200, 40, 0, 10, 0, 0, "MID_Hello")
	return container("FLYT", 0x09000000, fontList("T.fcpx"), title, parts)
}

// --- parser tests -----------------------------------------------------------

func TestParseFontMetrics(t *testing.T) {
	f, err := ParseFont(buildFont(map[rune]uint8{'A': 7, 'B': 3}))
	if err != nil {
		t.Fatal(err)
	}
	if f.Height != 10 || f.DefaultAdvance != 6 || f.LineFeed != 10 {
		t.Fatalf("FINF fields = height %d default %d feed %d", f.Height, f.DefaultAdvance, f.LineFeed)
	}
	if g, ok := f.Glyph('A'); !ok || g != 0 {
		t.Fatalf("Glyph(A) = %d, %v", g, ok)
	}
	if g, ok := f.Glyph('C'); !ok || g != 2 {
		t.Fatalf("Glyph(C) = %d, %v", g, ok)
	}
	if a, ok := f.Advance('A'); !ok || a != 7 {
		t.Fatalf("Advance(A) = %d, %v", a, ok)
	}
	if a, ok := f.Advance('B'); !ok || a != 3 {
		t.Fatalf("Advance(B) = %d, %v", a, ok)
	}
	if _, ok := f.Advance('!'); ok {
		t.Fatal("Advance(!) reported a known glyph")
	}
}

func TestParseLayoutPanes(t *testing.T) {
	l, err := ParseLayout(buildLayoutWithPart())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Fonts) != 1 || l.Fonts[0] != "T.fcpx" {
		t.Fatalf("fonts = %v", l.Fonts)
	}
	if len(l.Panes) != 2 {
		t.Fatalf("panes = %d: %+v", len(l.Panes), l.Panes)
	}
	var title, body *TextPane
	for i := range l.Panes {
		switch l.Panes[i].Path {
		case "T_Title":
			title = &l.Panes[i]
		case "L_Body/T_Txt":
			body = &l.Panes[i]
		}
	}
	if title == nil || body == nil {
		t.Fatalf("missing panes: %+v", l.Panes)
	}
	if title.Label != "MID_Hello" {
		t.Fatalf("title label = %q", title.Label)
	}
	if body.DeclaredWidth != 100 || body.Width != 40 || !body.Overridden {
		t.Fatalf("part override not applied: %+v", body)
	}
	if body.Height != 20 || body.FontSizeX != 10 || body.FontName != "T.fcpx" {
		t.Fatalf("part fields: %+v", body)
	}
}

func TestSanitize(t *testing.T) {
	in := "<#LIT:3C>a<#CTRL:0E>b<#TAG:EMPTY:c>c<#TAGEND:EMPTY:c>"
	if got := Sanitize(in); got != "<abc" {
		t.Fatalf("Sanitize = %q", got)
	}
	if got := Sanitize("plain"); got != "plain" {
		t.Fatalf("Sanitize(plain) = %q", got)
	}
}

func TestMeasureWrapAndOverflow(t *testing.T) {
	f, err := ParseFont(buildFont(map[rune]uint8{'A': 5, 'B': 5, 'C': 5, 'D': 5, ' ': 6}))
	if err != nil {
		t.Fatal(err)
	}
	pane := TextPane{Width: 20, Height: 30, FontSizeX: 10, FontIndex: 0}
	m := Measure(f, "AB CD", pane)
	if len(m.Lines) != 2 || m.Lines[0] != "AB" || m.Lines[1] != "CD" {
		t.Fatalf("lines = %#v", m.Lines)
	}
	if m.MaxLineWidth != 10 {
		t.Fatalf("max width = %v", m.MaxLineWidth)
	}
	if m.UsedHeight != 20 {
		t.Fatalf("used height = %v", m.UsedHeight)
	}
}

func TestMeasureExplicitNewlineAndCharSpace(t *testing.T) {
	f, _ := ParseFont(buildFont(nil))
	pane := TextPane{Width: 100, Height: 30, FontSizeX: 10, CharSpace: 1}
	m := Measure(f, "AB\nC", pane)
	if len(m.Lines) != 2 {
		t.Fatalf("lines = %#v", m.Lines)
	}
	// A and B advance 5 units each at size 10 / height 10, plus one gap.
	if got := m.LineWidths[0]; got != 11 {
		t.Fatalf("line width with charSpace = %v", got)
	}
	if m.LineWidths[1] != 5 {
		t.Fatalf("second line width = %v", m.LineWidths[1])
	}
}

// TestStructuralHeightIsNotTextOverflow covers a box shorter than one line of
// its own font. Every string fails there, so the mismatch belongs to the layout;
// TextOverflow must stay false while the raw HeightOverflow flag still reports
// the geometry.
func TestStructuralHeightIsNotTextOverflow(t *testing.T) {
	f := &Font{Name: "T", Height: 10, DefaultAdvance: 6,
		advances: map[uint16]uint8{0: 5, 1: 5},
		cmaps:    []cmapBlock{{begin: 'A', end: 'Z', method: 0, data: 0}},
		data:     make([]byte, 8),
	}
	set := NewFontSet()
	set.Add(f)

	// FontSizeX 10 gives a 10-unit line height. A 6-unit box cannot hold it.
	short := TextPane{Path: "T", Width: 100, Height: 6, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err := Check("L", short, "MID_X", "AB", set)
	if err != nil {
		t.Fatal(err)
	}
	if !fd.HeightOverflow {
		t.Fatalf("expected the raw height overflow flag: %+v", fd)
	}
	if !fd.StructuralHeight {
		t.Fatalf("expected StructuralHeight for a single line in a 6px box: %+v", fd)
	}
	if fd.TextOverflow() {
		t.Fatal("a single line in a box shorter than one line must not be attributed to the text")
	}

	// The same short box with a string that wraps to two lines: the extra line
	// is the text's own doing, so it is a text overflow even though the box is
	// also too short for one line. Width 10 holds "AB" but not "AB CD".
	shortWide := TextPane{Path: "T", Width: 10, Height: 6, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err = Check("L", shortWide, "MID_X", "AB CD", set)
	if err != nil {
		t.Fatal(err)
	}
	if len(fd.Lines) != 2 {
		t.Fatalf("expected two wrapped lines, got %v", fd.Lines)
	}
	if fd.StructuralHeight {
		t.Fatal("a wrapped string must not be excused as structural")
	}
	if !fd.TextOverflow() {
		t.Fatal("the wrapped extra line is the text's overflow")
	}

	// The same string in a box that can hold one line but not two is also the
	// text's problem.
	tall := TextPane{Path: "T", Width: 100, Height: 12, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err = Check("L", tall, "MID_X", "AB\nCD", set)
	if err != nil {
		t.Fatal(err)
	}
	if !fd.HeightOverflow || fd.StructuralHeight {
		t.Fatalf("a 12px box holds one 10px line: overflow=%v structural=%v", fd.HeightOverflow, fd.StructuralHeight)
	}
	if !fd.TextOverflow() {
		t.Fatal("a wrap that exceeds the box is the text's overflow")
	}
}

// TestParagraphsAndWrapIndependence covers the distinction between an overflow
// the text forces with its own newlines and one that only appears after the
// engine wraps a paragraph at spaces.
func TestParagraphsAndWrapIndependence(t *testing.T) {
	f := &Font{Name: "T", Height: 10, DefaultAdvance: 6,
		advances: map[uint16]uint8{0: 5, 1: 5, 2: 5},
		cmaps:    []cmapBlock{{begin: 'A', end: 'Z', method: 0, data: 0}},
		data:     make([]byte, 8),
	}
	set := NewFontSet()
	set.Add(f)

	// Four explicit paragraphs, two lines of capacity.
	pane := TextPane{Path: "T", Width: 100, Height: 20, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err := Check("L", pane, "MID_X", "A\nB\nC\nD", set)
	if err != nil {
		t.Fatal(err)
	}
	if fd.Paragraphs != 4 {
		t.Fatalf("Paragraphs = %d, want 4", fd.Paragraphs)
	}
	if fd.LineCapacity() != 2 {
		t.Fatalf("LineCapacity = %d, want 2", fd.LineCapacity())
	}
	if !fd.HeightOverflow {
		t.Fatal("four paragraphs in a two-line box must overflow")
	}
	if !fd.WrapIndependent() {
		t.Fatal("explicit newlines that exceed the capacity are wrap-independent")
	}

	// A single paragraph with no explicit newline that fits each word but needs
	// more lines than the box holds depends on the line-breaking strategy.
	wrapBox := TextPane{Path: "T", Width: 20, Height: 30, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err = Check("L", wrapBox, "MID_X", "AAA AAA AAA AAA AAA", set)
	if err != nil {
		t.Fatal(err)
	}
	if fd.Paragraphs != 1 {
		t.Fatalf("Paragraphs = %d, want 1", fd.Paragraphs)
	}
	if fd.WidthOverflow {
		t.Fatalf("each three-letter word fits 20px, so no line should overflow width: %v", fd.Lines)
	}
	if !fd.HeightOverflow {
		t.Fatalf("expected a height overflow: used %.1f of %.1f", fd.UsedHeight, fd.Height)
	}
	if fd.WrapIndependent() {
		t.Fatal("a wrap-only overflow must not be reported as wrap-independent")
	}

	// A width overflow is independent regardless of capacity.
	narrow := TextPane{Path: "T", Width: 20, Height: 40, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err = Check("L", narrow, "MID_X", "AAAAAAAAAA", set)
	if err != nil {
		t.Fatal(err)
	}
	if !fd.WidthOverflow || !fd.WrapIndependent() {
		t.Fatalf("a width overflow is wrap-independent: %+v", fd)
	}
}

func TestReportTextOverflowsSkipsStructural(t *testing.T) {
	f := &Font{Name: "T", Height: 10, DefaultAdvance: 6,
		advances: map[uint16]uint8{0: 5},
		cmaps:    []cmapBlock{{begin: 'A', end: 'Z', method: 0, data: 0}},
		data:     make([]byte, 8),
	}
	set := NewFontSet()
	set.Add(f)
	var rep Report
	short := TextPane{Path: "T", Width: 100, Height: 6, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err := Check("L", short, "MID_X", "A", set)
	if err != nil {
		t.Fatal(err)
	}
	rep.Add(fd)
	wide := TextPane{Path: "W", Width: 4, Height: 100, FontSizeX: 10, FontName: "T.fcpx"}
	fd, err = Check("L", wide, "MID_Y", "AAA", set)
	if err != nil {
		t.Fatal(err)
	}
	rep.Add(fd)
	if got := rep.Overflows(); got != 2 {
		t.Fatalf("Overflows = %d, want both raw findings", got)
	}
	if got := rep.TextOverflows(); got != 1 {
		t.Fatalf("TextOverflows = %d, want only the width overflow", got)
	}
}

func TestCheckFlags(t *testing.T) {
	f := &Font{Name: "T", Height: 10, DefaultAdvance: 6,
		advances: map[uint16]uint8{0: 5, 1: 5, 2: 5, 3: 5},
		cmaps:    []cmapBlock{{begin: 'A', end: 'Z', method: 0, data: 0}},
		data:     make([]byte, 8),
	}
	set := NewFontSet()
	set.Add(f)
	pane := TextPane{Path: "T", Width: 10, Height: 10, FontSizeX: 10, FontName: "T.fcpx", MaxLength: 3}
	fd, err := Check("L", pane, "MID_X", "AB", set)
	if err != nil {
		t.Fatal(err)
	}
	if fd.WidthOverflow || fd.HeightOverflow || fd.Truncated {
		t.Fatalf("unexpected flags: %+v", fd)
	}
	fd, _ = Check("L", pane, "MID_X", "ABCD", set)
	if !fd.WidthOverflow || !fd.Truncated {
		t.Fatalf("expected width overflow and truncation: %+v", fd)
	}
	fd, _ = Check("L", pane, "MID_X", "AB\nCD", set)
	if !fd.HeightOverflow {
		t.Fatalf("expected height overflow: %+v", fd)
	}
}

func TestMissingGlyphReported(t *testing.T) {
	f := &Font{Name: "T", Height: 10, DefaultAdvance: 6,
		advances: map[uint16]uint8{0: 5},
		cmaps:    []cmapBlock{{begin: 'A', end: 'A', method: 0, data: 0}},
		data:     make([]byte, 8),
	}
	set := NewFontSet()
	set.Add(f)
	fd, err := Check("L", TextPane{Path: "T", Width: 100, Height: 10, FontSizeX: 10, FontName: "T.fcpx"}, "MID_X", "AZ", set)
	if err != nil {
		t.Fatal(err)
	}
	if len(fd.MissingGlyphs) != 1 || fd.MissingGlyphs[0] != "Z" {
		t.Fatalf("missing glyphs = %v", fd.MissingGlyphs)
	}
	if fd.Status() != "MISSING GLYPH" {
		t.Fatalf("status = %q", fd.Status())
	}
}

// --- font metric fallback tests ---------------------------------------------

// TestParseFontDefaultAdvanceIsNotTheSideBearing asserts the FINF fallback
// advance is read from +10 (default advance), not +8 (default left side
// bearing). Every shipped font stores zero at +8, so the old offset measured
// every unmapped rune as zero width.
func TestParseFontDefaultAdvanceIsNotTheSideBearing(t *testing.T) {
	f, err := ParseFont(buildFont(nil))
	if err != nil {
		t.Fatal(err)
	}
	if f.DefaultAdvance != 6 {
		t.Fatalf("DefaultAdvance = %d, want 6 from FINF+10", f.DefaultAdvance)
	}
	if a, ok := f.Advance('!'); ok || a != 6 {
		t.Fatalf("Advance(!) = %d, %v; want the 6-unit fallback and ok=false", a, ok)
	}
}

// TestParseFontDefaultAdvanceFallsBackToWidth covers a font that leaves the
// default advance byte empty. The measurement must stay non-zero so an unmapped
// rune is an upper bound rather than a silent zero.
func TestParseFontDefaultAdvanceFallsBackToWidth(t *testing.T) {
	raw := buildFont(nil)
	// Locate FINF and clear its default-advance byte.
	hdr, err := parseHeader(raw, "FFNT")
	if err != nil {
		t.Fatal(err)
	}
	sections, err := splitSections(raw, hdr)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sections {
		if s.magic == "FINF" {
			raw[s.offset+8+10] = 0
		}
	}
	f, err := ParseFont(raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.DefaultAdvance != f.Width {
		t.Fatalf("DefaultAdvance = %d, want the %d-unit width fallback", f.DefaultAdvance, f.Width)
	}
}

// buildSparseFont returns a font whose only character map is a method-2 sparse
// table using the real on-disk shape: a u32 count followed by (u32 code point,
// u32 glyph index) entries.
func buildSparseFont(entries [][2]uint32) []byte {
	finf := make([]byte, 0x18)
	finf[1] = 70
	finf[2] = 49
	finf[3] = 51
	put16(finf, 4, 70)
	finf[9] = 49
	finf[10] = 49
	finf[11] = 1

	cwdh := make([]byte, 0x10+len(entries)*3)
	put16(cwdh, 0, 0)
	put16(cwdh, 2, uint16(len(entries)-1))
	for i := range entries {
		cwdh[8+i*3+1] = 40
		cwdh[8+i*3+2] = uint8(20 + i)
	}

	// Section data starts eight bytes after the section offset, so the sparse
	// payload (file offset section+0x18) lives at index 0x10 of this slice.
	cmap := make([]byte, 0x10+4+len(entries)*8)
	put32(cmap, 0, 0)
	put32(cmap, 4, 0xFFFF)
	put16(cmap, 8, 2) // method 2: sparse table
	put32(cmap, 0x0C, 0)
	put32(cmap, 0x10, uint32(len(entries)))
	for i, e := range entries {
		put32(cmap, 0x10+4+i*8, e[0])
		put32(cmap, 0x10+4+i*8+4, e[1])
	}

	return container("FFNT", 0x00040000, mkSection("FINF", finf), mkSection("CWDH", cwdh), mkSection("CMAP", cmap))
}

// TestParseFontSparseCMapUsesWideEntries guards the method-2 stride. Decoding
// the count as u16 and the entries as u16 pairs truncates every code point to
// its low half, so a code point above 0xFF resolved to the wrong glyph or to
// none at all.
func TestParseFontSparseCMapUsesWideEntries(t *testing.T) {
	// 0x2265 ("≥") and 0x2014 ("—") are both above 0xFF and appear in the
	// shipped corpus. Their low halves are shared with other code points, so a
	// 16-bit reader cannot resolve them.
	f, err := ParseFont(buildSparseFont([][2]uint32{
		{0x41, 0},
		{0x2014, 1},
		{0x2265, 2},
	}))
	if err != nil {
		t.Fatal(err)
	}
	for want, glyph := range map[rune]uint16{'A': 0, '—': 1, '≥': 2} {
		got, ok := f.Glyph(want)
		if !ok || got != glyph {
			t.Errorf("Glyph(%q) = %d, %v; want %d, true", want, got, ok, glyph)
		}
		if _, ok := f.Advance(want); !ok {
			t.Errorf("Advance(%q) reported no glyph", want)
		}
	}
}

// TestParseFontSparseCMapRejectsTruncatedTable covers a payload whose declared
// count runs past the section: the lookup must fail closed instead of reading
// past the buffer.
func TestParseFontSparseCMapRejectsTruncatedTable(t *testing.T) {
	raw := buildSparseFont([][2]uint32{{0x2265, 0}})
	hdr, _ := parseHeader(raw, "FFNT")
	sections, _ := splitSections(raw, hdr)
	for _, s := range sections {
		if s.magic == "CMAP" {
			put32(raw, s.offset+8+0x10, 0xFFFF) // claim far more entries than present
		}
	}
	f, err := ParseFont(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Glyph('≥'); ok {
		t.Fatal("truncated sparse table resolved a glyph")
	}
	if a, ok := f.Advance('≥'); ok || a != f.DefaultAdvance {
		t.Fatalf("Advance(≥) = %d, %v; want the %d fallback and ok=false", a, ok, f.DefaultAdvance)
	}
}

func TestNormalizeFontName(t *testing.T) {
	cases := map[string]string{
		"System.fcpx":            "System",
		"__System.bffnt":         "System",
		"/a/b/__FEFont.bffnt":    "FEFont",
		"FEFont_Large.fcpx":      "FEFont_Large",
		`C:\fonts\__Cyber.bffnt`: "Cyber",
	}
	for in, want := range cases {
		if got := NormalizeFontName(in); got != want {
			t.Errorf("NormalizeFontName(%q) = %q, want %q", in, got, want)
		}
	}
	if names := NewFontSet().Names(); names == nil {
		t.Fatal("Names returned nil, want empty slice")
	}
}

// --- dynamic token expansion tests -----------------------------------------

func selectorToken(t *testing.T, forms ...string) string {
	t.Helper()
	token, err := msbt.EncodePluralSelectorToken(4, 0, forms)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// buildSelectorTestFont maps A..Z with a two-unit advance for I and a nine-unit
// advance for M, default 6. Other letters advance 5.
func buildSelectorTestFont(t *testing.T) *Font {
	t.Helper()
	f, err := ParseFont(buildFont(map[rune]uint8{'I': 2, 'M': 9}))
	if err != nil {
		t.Fatal(err)
	}
	f.Name = "T.fcpx"
	return f
}

func TestResolveTextStripMatchesSanitize(t *testing.T) {
	in := "<#LIT:3C>a<#CTRL:0E>b<#TAG:0001:0000:0000:>c<#TAGEND:EMPTY:c>" + selectorToken(t, "turn", "turns")
	got, warnings := ResolveText(nil, in, TextPane{}, MeasureOptions{})
	if want := Sanitize(in); got != want {
		t.Fatalf("ResolveText(strip) = %q, want Sanitize %q", got, want)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestResolveTextChoosesPluralFormByWidth(t *testing.T) {
	f := buildSelectorTestFont(t)
	// "IIII" is four bytes but eight units wide; "MMM" is three bytes but 27
	// units wide. Width, not byte length, must decide.
	text := "gain " + selectorToken(t, "IIII", "MMM") + " now"
	pane := TextPane{FontSizeX: 10}

	got, warnings := ResolveText(f, text, pane, MeasureOptions{Expansion: ExpandLongest})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if got != "gain MMM now" {
		t.Fatalf("longest form = %q, want %q", got, "gain MMM now")
	}

	got, _ = ResolveText(f, text, pane, MeasureOptions{Expansion: ExpandShortest})
	if got != "gain IIII now" {
		t.Fatalf("shortest form = %q, want %q", got, "gain IIII now")
	}

	if got, _ := ResolveText(f, text, pane, MeasureOptions{}); got != "gain  now" {
		t.Fatalf("strip form = %q, want %q", got, "gain  now")
	}
}

func TestResolveTextNumberPlaceholder(t *testing.T) {
	text := "Grants Hit<#TAG:0001:0000:0000:> for <#TAG:0001:0002:0000:> turns"
	pane := TextPane{FontSizeX: 10}

	got, warnings := ResolveText(nil, text, pane, MeasureOptions{Expansion: ExpandLongest})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if want := "Grants Hit9999 for 9999 turns"; got != want {
		t.Fatalf("longest placeholder = %q, want %q", got, want)
	}

	got, _ = ResolveText(nil, text, pane, MeasureOptions{Expansion: ExpandShortest})
	if want := "Grants Hit0 for 0 turns"; got != want {
		t.Fatalf("shortest placeholder = %q, want %q", got, want)
	}

	got, _ = ResolveText(nil, text, pane, MeasureOptions{Expansion: ExpandLongest, NumberPlaceholder: "42"})
	if want := "Grants Hit42 for 42 turns"; got != want {
		t.Fatalf("custom placeholder = %q, want %q", got, want)
	}
}

func TestResolveTextMalformedTagWarns(t *testing.T) {
	// The payload declares one byte but carries none.
	text := "before<#TAG:0004:0000:0001:>after"
	got, warnings := ResolveText(nil, text, TextPane{}, MeasureOptions{Expansion: ExpandLongest})
	if got != "beforeafter" {
		t.Fatalf("malformed token not removed: %q", got)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one", warnings)
	}
}

func TestMeasureWithOptionsExpandsBeforeWrapping(t *testing.T) {
	f, err := ParseFont(buildFont(map[rune]uint8{'M': 9, 'I': 2}))
	if err != nil {
		t.Fatal(err)
	}
	pane := TextPane{Width: 40, Height: 100, FontSizeX: 10}
	text := "ab " + selectorToken(t, "IIII", "MMM")

	long, warnings := MeasureWithOptions(f, text, pane, MeasureOptions{Expansion: ExpandLongest})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	short, _ := MeasureWithOptions(f, text, pane, MeasureOptions{Expansion: ExpandShortest})

	if long.Text != "ab MMM" || short.Text != "ab IIII" {
		t.Fatalf("resolved texts = %q / %q", long.Text, short.Text)
	}
	if long.NaturalWidth <= short.NaturalWidth {
		t.Fatalf("longest natural width %.1f is not above shortest %.1f", long.NaturalWidth, short.NaturalWidth)
	}
	if !long.Wraps || short.Wraps {
		t.Fatalf("wrapping should depend on the selected form: longest wraps=%v shortest wraps=%v", long.Wraps, short.Wraps)
	}
}

func TestCheckWithOptionsRecordsExpansion(t *testing.T) {
	f := buildSelectorTestFont(t)
	set := NewFontSet()
	set.Add(f)
	pane := TextPane{Path: "T", Width: 10, Height: 10, FontSizeX: 10, FontName: "T.fcpx"}
	text := selectorToken(t, "I", "MMMM")

	plain, err := Check("L", pane, "MID_X", text, set)
	if err != nil {
		t.Fatal(err)
	}
	if plain.WidthOverflow || plain.Expansion != "" || plain.NumberPlaceholder != "" {
		t.Fatalf("plain check = %+v", plain)
	}

	long, err := CheckWithOptions("L", pane, "MID_X", text, set, MeasureOptions{Expansion: ExpandLongest})
	if err != nil {
		t.Fatal(err)
	}
	if long.Expansion != "longest" || long.NumberPlaceholder != DefaultLongNumberPlaceholder {
		t.Fatalf("longest metadata = %q / %q", long.Expansion, long.NumberPlaceholder)
	}
	if !long.WidthOverflow {
		t.Fatalf("longest form should overflow the 10px box: %.1f", long.MaxLineWidth)
	}
}

// --- additional dynamic token groups ----------------------------------------

// TestResolveTextFormSelectorGroupFive covers the second form-list selector.
// Skill descriptions carry it as <#TAG:0005:…> with the same payload encoding
// as group 4. Treating it as zero-width dropped a whole word from the measured
// width.
func TestResolveTextFormSelectorGroupFive(t *testing.T) {
	f := buildSelectorTestFont(t)
	token, err := msbt.EncodePluralSelectorToken(5, 0, []string{"I", "MMMM"})
	if err != nil {
		t.Fatal(err)
	}
	text := token + " Hit"
	pane := TextPane{FontSizeX: 10}

	longest, warnings := ResolveText(f, text, pane, MeasureOptions{Expansion: ExpandLongest})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if longest != "MMMM Hit" {
		t.Fatalf("group-5 longest = %q, want %q", longest, "MMMM Hit")
	}
	shortest, _ := ResolveText(f, text, pane, MeasureOptions{Expansion: ExpandShortest})
	if shortest != "I Hit" {
		t.Fatalf("group-5 shortest = %q, want %q", shortest, "I Hit")
	}
	// Strip still removes the token, matching the historical behaviour.
	if stripped, _ := ResolveText(f, text, pane, MeasureOptions{}); stripped != " Hit" {
		t.Fatalf("group-5 strip = %q, want %q", stripped, " Hit")
	}
}

// TestResolveTextNameAndDatePlaceholders covers the two argument groups that
// were previously dropped even though they draw text.
func TestResolveTextNameAndDatePlaceholders(t *testing.T) {
	pane := TextPane{FontSizeX: 10}
	text := "meet <#TAG:0002:0000:0000:> on <#TAG:0007:0000:0000:>"

	got, warnings := ResolveText(nil, text, pane, MeasureOptions{Expansion: ExpandLongest})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	want := "meet " + MeasureOptions{Expansion: ExpandLongest}.namePlaceholder() +
		" on " + MeasureOptions{Expansion: ExpandLongest}.datePlaceholder()
	if got != want {
		t.Fatalf("longest = %q, want %q", got, want)
	}

	short, _ := ResolveText(nil, text, pane, MeasureOptions{Expansion: ExpandShortest})
	wantShort := "meet " + MeasureOptions{Expansion: ExpandShortest}.namePlaceholder() +
		" on " + MeasureOptions{Expansion: ExpandShortest}.datePlaceholder()
	if short != wantShort {
		t.Fatalf("shortest = %q, want %q", short, wantShort)
	}
	// The long pass must not be narrower than the short one, otherwise the
	// range is inverted and an overflow could be hidden.
	if len(want) < len(wantShort) {
		t.Fatalf("long placeholder %q is not wider than short %q", want, wantShort)
	}
}

// TestHasDynamicTokens pins which token groups force a shortest/longest pair.
func TestHasDynamicTokens(t *testing.T) {
	cases := map[string]bool{
		"plain text":                           false,
		"<#CTRL:0E>only markup":                false,
		"<#TAG:0001:0000:0000:> Effect":        true,
		"<#TAG:0002:0000:0000:>'s Presence":    true,
		"<#TAG:0007:0000:0000:>":               true,
		"<#TAG:0000:0003:0002:0400>emphasis":   false,
		"<#TAG:0008:0001:0000:>name<#TAGEND:>": false,
	}
	for in, want := range cases {
		if got := HasDynamicTokens(in); got != want {
			t.Errorf("HasDynamicTokens(%q) = %v, want %v", in, got, want)
		}
	}
	// A group-4/5 selector built by the encoder must be detected too.
	sel, err := msbt.EncodePluralSelectorToken(4, 0, []string{"turn", "turns"})
	if err != nil {
		t.Fatal(err)
	}
	if !HasDynamicTokens(sel) {
		t.Errorf("HasDynamicTokens(%q) = false, want true", sel)
	}
}

func TestParseExpansionMode(t *testing.T) {
	cases := map[string]ExpansionMode{
		"":         ExpandStrip,
		"strip":    ExpandStrip,
		"short":    ExpandShortest,
		"shortest": ExpandShortest,
		"long":     ExpandLongest,
		"longest":  ExpandLongest,
		" LONGEST": ExpandLongest,
	}
	for in, want := range cases {
		got, err := ParseExpansionMode(in)
		if err != nil {
			t.Errorf("ParseExpansionMode(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseExpansionMode(%q) = %v, want %v", in, got, want)
		}
	}
	if _, err := ParseExpansionMode("widest"); err == nil {
		t.Fatal("ParseExpansionMode(widest) should fail")
	}
}

// buildPartsGroup returns a prt1 section for one part table plus the mounted
// template name stored after it. A group with an empty mount is a widget that
// instantiates nothing.
func buildPartsGroup(group string, partCount int, mount string) []byte {
	data := make([]byte, 0x58+partCount*0x28)
	copy(data[4:28], group)
	put32(data, 0x4C, uint32(partCount))
	putF32(data, 0x3C, 1)
	putF32(data, 0x40, 1)
	putF32(data, 0x44, 680)
	putF32(data, 0x48, 40)
	if mount != "" {
		start := 0x58 + partCount*0x28
		data = append(data[:start], mount...)
		data = append(data, 0)
	}
	return mkSection("prt1", data)
}

func TestParseLayoutRecordsPartMounts(t *testing.T) {
	// A menu-item widget that mounts Common_TroopMenu_ItemName in two slots.
	layout := container("FLYT", 0x09000000,
		fontList("T.fcpx"),
		buildPartsGroup("L_ItemName00", 1, "Common_TroopMenu_ItemName"),
		buildPartsGroup("L_ItemName01", 1, "Common_TroopMenu_ItemName"),
		buildPartsGroup("L_Icon", 0, "Common_ItemIcon"),
	)
	l, err := ParseLayout(layout)
	if err != nil {
		t.Fatalf("ParseLayout: %v", err)
	}
	want := []PartMount{
		{Group: "L_ItemName00", Template: "Common_TroopMenu_ItemName"},
		{Group: "L_ItemName01", Template: "Common_TroopMenu_ItemName"},
		{Group: "L_Icon", Template: "Common_ItemIcon"},
	}
	if len(l.Mounts) != len(want) {
		t.Fatalf("mounts = %+v, want %+v", l.Mounts, want)
	}
	for i := range want {
		if l.Mounts[i] != want[i] {
			t.Errorf("mount[%d] = %+v, want %+v", i, l.Mounts[i], want[i])
		}
	}
}

func TestParseLayoutNoMountIsNotReported(t *testing.T) {
	// A parts group with a part table but no trailing template name mounts
	// nothing; a group whose tail is inside the part table must not be
	// mistaken for a name.
	layout := container("FLYT", 0x09000000,
		fontList("T.fcpx"),
		buildPartsGroup("L_Empty", 0, ""),
		buildPartsGroup("L_Inline", 1, ""),
	)
	l, err := ParseLayout(layout)
	if err != nil {
		t.Fatalf("ParseLayout: %v", err)
	}
	if len(l.Mounts) != 0 {
		t.Fatalf("mounts = %+v, want none", l.Mounts)
	}
}

func TestTemplateConsumersInvertsMounts(t *testing.T) {
	parent := container("FLYT", 0x09000000,
		fontList("T.fcpx"),
		buildPartsGroup("L_MenuItem00", 0, "Common_JobList_MenuItem"),
	)
	other := container("FLYT", 0x09000000,
		fontList("T.fcpx"),
		buildPartsGroup("L_MenuItem01", 0, "Common_JobList_MenuItem"),
		buildPartsGroup("L_MenuItem02", 0, "Common_JobList_MenuItem"),
	)
	p, err := ParseLayout(parent)
	if err != nil {
		t.Fatalf("ParseLayout(parent): %v", err)
	}
	o, err := ParseLayout(other)
	if err != nil {
		t.Fatalf("ParseLayout(other): %v", err)
	}
	got := TemplateConsumers([]*Layout{p, o}, []string{"Common_JobList", "Hub_Temple_RankSelect"})
	users := got["Common_JobList_MenuItem"]
	if len(users) != 2 {
		t.Fatalf("consumers = %v, want two mounting layouts", users)
	}
	if _, ok := got["Common_Unmounted"]; ok {
		t.Error("a template with no mount must not appear in the consumer map")
	}
}
