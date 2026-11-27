package layoutfit

import (
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Measurement is the result of laying a string out inside one text box.
type Measurement struct {
	// Text is the string with markup tokens removed, as it is drawn.
	Text string
	// Lines holds the wrapped lines, including empty lines produced by
	// explicit line breaks.
	Lines []string
	// LineWidths holds the drawn width of each line in layout pixels.
	LineWidths []float64
	// MaxLineWidth is the widest line in layout pixels.
	MaxLineWidth float64
	// NaturalWidth is the widest explicit paragraph measured on one line,
	// before any wrapping. Comparing it with the box width shows whether the
	// string needs to wrap or fits as a single line.
	NaturalWidth float64
	// Wraps reports that at least one paragraph had to be broken into more
	// than one line to stay inside the box width.
	Wraps bool
	// Paragraphs is the number of explicit paragraphs (newline-separated
	// spans). When Paragraphs alone exceeds the lines a box can hold, the
	// overflow does not depend on any wrap decision.
	Paragraphs int
	// LineHeight is the vertical advance between baselines.
	LineHeight float64
	// UsedHeight is LineHeight multiplied by the number of lines.
	UsedHeight float64
	// Missing lists runes the font has no glyph for. They are still measured
	// with the font's default advance so the result is an upper bound.
	Missing []rune
	// Truncated reports a pane that limits the string length and a string that
	// exceeds it.
	Truncated bool
}

// Measure lays text out in pane using font f. Markup tokens are stripped first,
// matching the drawn string. Widths are computed from the glyph advances scaled
// by FontSizeX/Height, as the layout engine does, plus any per-character
// spacing. Explicit newlines are honoured and each resulting paragraph is
// greedily wrapped at word boundaries, which is what the engine does for text
// that overflows a line.
func Measure(f *Font, text string, pane TextPane) Measurement {
	return measureResolved(f, Sanitize(text), pane)
}

// MeasureWithOptions resolves dynamic tokens before measuring. Plural selectors
// are replaced with their narrowest or widest form and numeric arguments with a
// configurable placeholder, so a static check reports a width range instead of
// dropping the runtime value. The returned warnings list tokens that could not
// be decoded; those tokens are removed.
func MeasureWithOptions(f *Font, text string, pane TextPane, opt MeasureOptions) (Measurement, []string) {
	resolved, warnings := ResolveText(f, text, pane, opt)
	return measureResolved(f, resolved, pane), warnings
}

func measureResolved(f *Font, text string, pane TextPane) Measurement {
	m := Measurement{Text: text}

	size := pane.FontSizeX
	lineHeight := pane.FontSizeY
	if lineHeight <= 0 {
		lineHeight = size
	}
	lineHeight += pane.LineSpace
	if lineHeight <= 0 {
		lineHeight = size
	}
	m.LineHeight = lineHeight

	missing := map[rune]bool{}
	width := func(line string) float64 {
		units := 0
		n := 0
		for _, r := range line {
			a, ok := f.Advance(r)
			if !ok {
				missing[r] = true
			}
			units += int(a)
			n++
		}
		w := float64(units) * size / float64(f.Height)
		if n > 1 && pane.CharSpace != 0 {
			w += pane.CharSpace * float64(n-1)
		}
		return w
	}

	for _, paragraph := range strings.Split(m.Text, "\n") {
		m.Paragraphs++
		if nw := width(strings.TrimRight(paragraph, " ")); nw > m.NaturalWidth {
			m.NaturalWidth = nw
		}
		wrapped := wrapParagraph(paragraph, pane.Width, width)
		if len(wrapped) > 1 {
			m.Wraps = true
		}
		for _, line := range wrapped {
			m.Lines = append(m.Lines, line)
			lw := width(strings.TrimRight(line, " "))
			m.LineWidths = append(m.LineWidths, lw)
			if lw > m.MaxLineWidth {
				m.MaxLineWidth = lw
			}
		}
	}
	m.UsedHeight = float64(len(m.Lines)) * lineHeight

	for r := range missing {
		m.Missing = append(m.Missing, r)
	}
	sort.Slice(m.Missing, func(i, j int) bool { return m.Missing[i] < m.Missing[j] })

	if pane.MaxLength > 0 && len([]rune(m.Text)) > int(pane.MaxLength) {
		m.Truncated = true
	}
	return m
}

// wrapParagraph splits a single logical line into display lines. A word wider
// than the box is kept on its own line; the resulting overflow is reported by
// the caller through the measured width rather than by dropping text.
func wrapParagraph(paragraph string, width float64, measure func(string) float64) []string {
	if width <= 0 {
		return []string{paragraph}
	}
	words := strings.Split(paragraph, " ")
	lines := []string{}
	cur := ""
	for _, w := range words {
		switch {
		case cur == "":
			cur = w
		case measure(cur+" "+w) <= width:
			cur += " " + w
		default:
			lines = append(lines, cur)
			cur = w
		}
	}
	return append(lines, cur)
}

// Sanitize removes the reviewable markup tokens used in the translation corpus
// and the LMS control sequences they encode. Tokens carry no drawn width; a
// literal '<' that was escaped as <#LIT:3C> is restored.
func Sanitize(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '<' && i+1 < len(s) && s[i+1] == '#' {
			end := strings.IndexByte(s[i:], '>')
			if end < 0 {
				b.WriteByte(s[i])
				i++
				continue
			}
			token := s[i : i+end+1]
			if strings.HasPrefix(token, "<#LIT:") && len(token) == 9 {
				if v, err := hex.DecodeString(token[6:8]); err == nil {
					b.Write(v)
				}
			}
			i += end + 1
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// FontSet resolves the font names recorded in a layout to parsed fonts.
type FontSet struct {
	fonts map[string]*Font
}

// NewFontSet returns an empty font set.
func NewFontSet() *FontSet {
	return &FontSet{fonts: map[string]*Font{}}
}

// Add registers a font under its normalised name, which is also how layouts
// refer to it ("System.fcpx" and "__System.bffnt" are the same font).
func (s *FontSet) Add(f *Font) {
	name := NormalizeFontName(f.Name)
	if name == "" {
		return
	}
	s.fonts[name] = f
}

// Lookup returns the font for a layout font reference.
func (s *FontSet) Lookup(name string) (*Font, error) {
	key := NormalizeFontName(name)
	if f, ok := s.fonts[key]; ok {
		return f, nil
	}
	return nil, fmt.Errorf("font %q is not registered (have %s)", name, strings.Join(s.Names(), ", "))
}

// Names lists the registered fonts in sorted order.
func (s *FontSet) Names() []string {
	out := make([]string, 0, len(s.fonts))
	for n := range s.fonts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// NormalizeFontName reduces a layout or file reference to the shared font name:
// a directory is dropped, a leading "__" is removed, and a ".fcpx"/".bffnt"
// suffix is stripped.
func NormalizeFontName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimPrefix(name, "__")
	for _, suffix := range []string{".fcpx", ".bffnt"} {
		if strings.HasSuffix(strings.ToLower(name), suffix) {
			name = name[:len(name)-len(suffix)]
			break
		}
	}
	return name
}
