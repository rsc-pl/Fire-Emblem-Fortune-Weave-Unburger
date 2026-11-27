package layoutfit

import (
	"fmt"
	"sort"
)

// Finding is the fit result for one message drawn in one text box.
type Finding struct {
	Layout   string  `json:"layout"`
	Pane     string  `json:"pane"`
	Label    string  `json:"label,omitempty"`
	Font     string  `json:"font"`
	FontSize float64 `json:"font_size"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`

	// Overridden is true when the parts-group entry supplied the box size
	// rather than the embedded pane.
	Overridden bool `json:"size_override"`

	Lines      []string  `json:"lines"`
	LineWidths []float64 `json:"line_widths"`
	// Paragraphs is the number of explicit newline-separated paragraphs.
	Paragraphs   int     `json:"paragraphs"`
	LineHeight   float64 `json:"line_height"`
	MaxLineWidth float64 `json:"max_line_width"`
	NaturalWidth float64 `json:"natural_width"`
	Wraps        bool    `json:"wraps"`
	UsedHeight   float64 `json:"used_height"`

	WidthOverflow  bool `json:"width_overflow"`
	HeightOverflow bool `json:"height_overflow"`
	// StructuralHeight reports a box that cannot contain a single line of its
	// own font, for a string that draws only that one line. The height overflow
	// of such a box is a property of the layout rather than of the text: the
	// same single line fails for official English too. A string that wraps to
	// further lines is not structural, because those extra lines are its own.
	StructuralHeight bool `json:"structural_height"`
	Truncated        bool `json:"truncated"`

	MissingGlyphs []string `json:"missing_glyphs,omitempty"`
	Text          string   `json:"text"`

	// Expansion records the dynamic-token mode used for the measurement and
	// NumberPlaceholder the substitute used for numeric arguments. Both are
	// empty for a plain, historical measurement.
	Expansion         string   `json:"expansion,omitempty"`
	NumberPlaceholder string   `json:"number_placeholder,omitempty"`
	TokenWarnings     []string `json:"token_warnings,omitempty"`
}

// Status renders the fit verdict for tables.
func (f Finding) Status() string {
	switch {
	case f.WidthOverflow && f.HeightOverflow:
		return "OVERFLOW (width+height)"
	case f.WidthOverflow:
		return "OVERFLOW (width)"
	case f.HeightOverflow:
		return "OVERFLOW (height)"
	case f.Truncated:
		return "TRUNCATED"
	case len(f.MissingGlyphs) > 0:
		return "MISSING GLYPH"
	default:
		return "fits"
	}
}

// TextOverflow reports a width, height or truncation overflow that the string
// is responsible for. A height overflow in a box too short for a single line is
// excluded, because that box fails for every string and its mismatch belongs to
// the layout. Callers that bucket findings by attribution should use this
// rather than the raw flags.
func (f Finding) TextOverflow() bool {
	if f.WidthOverflow || f.Truncated {
		return true
	}
	return f.HeightOverflow && !f.StructuralHeight
}

// LineCapacity returns how many of the finding's lines the box can hold. It is
// zero when the box height or the line height is unknown.
func (f Finding) LineCapacity() int {
	if f.Height <= 0 || f.LineHeight <= 0 {
		return 0
	}
	return int(f.Height / f.LineHeight)
}

// WrapIndependent reports that the height overflow cannot be avoided by any
// line-breaking strategy. Two cases qualify: the text's own explicit newlines
// already need more lines than the box holds, or the box holds a single line
// while some paragraph is wider than the box and therefore needs a second. A
// result that only fails after breaking a paragraph at spaces depends on the
// engine's line breaking and on the undecoded pane wrap flag, so it is not
// independent.
func (f Finding) WrapIndependent() bool {
	if !f.HeightOverflow && !f.WidthOverflow && !f.Truncated {
		return false
	}
	if f.WidthOverflow || f.Truncated {
		return true
	}
	capacity := f.LineCapacity()
	if capacity <= 0 {
		return false
	}
	if f.Paragraphs > capacity {
		return true
	}
	return capacity < 2 && f.NaturalWidth > f.Width+0.01
}

// WidthPercent returns the widest line as a percentage of the box width.
func (f Finding) WidthPercent() float64 {
	if f.Width <= 0 {
		return 0
	}
	return 100 * f.MaxLineWidth / f.Width
}

// HeightPercent returns the used height as a percentage of the box height.
func (f Finding) HeightPercent() float64 {
	if f.Height <= 0 {
		return 0
	}
	return 100 * f.UsedHeight / f.Height
}

// Check measures text in pane. The message label is recorded for reporting;
// the caller resolves it to text.
func Check(layoutName string, p TextPane, label, text string, fonts *FontSet) (Finding, error) {
	return CheckWithOptions(layoutName, p, label, text, fonts, MeasureOptions{})
}

// CheckWithOptions measures text with dynamic tokens resolved according to opt.
func CheckWithOptions(layoutName string, p TextPane, label, text string, fonts *FontSet, opt MeasureOptions) (Finding, error) {
	font, err := fonts.Lookup(p.FontName)
	if err != nil {
		return Finding{}, fmt.Errorf("%s %s: %w", layoutName, p.Path, err)
	}
	m, warnings := MeasureWithOptions(font, text, p, opt)
	fd := Finding{
		Layout:        layoutName,
		Pane:          p.Path,
		Label:         label,
		Font:          NormalizeFontName(p.FontName),
		FontSize:      p.FontSizeX,
		Width:         p.Width,
		Height:        p.Height,
		Overridden:    p.Overridden,
		Lines:         m.Lines,
		LineWidths:    m.LineWidths,
		Paragraphs:    m.Paragraphs,
		LineHeight:    m.LineHeight,
		MaxLineWidth:  m.MaxLineWidth,
		NaturalWidth:  m.NaturalWidth,
		Wraps:         m.Wraps,
		UsedHeight:    m.UsedHeight,
		WidthOverflow: m.MaxLineWidth > p.Width+0.01,
		Truncated:     m.Truncated,
		Text:          m.Text,
		TokenWarnings: warnings,
	}
	exp := opt.normalized()
	if exp.Expansion != ExpandStrip {
		fd.Expansion = exp.Expansion.String()
		fd.NumberPlaceholder = exp.NumberPlaceholder
	}
	if p.Height > 0 {
		fd.HeightOverflow = m.UsedHeight > p.Height+0.01
		// StructuralHeight marks a height overflow that the box alone accounts
		// for: the box cannot hold even one line of its own font, and this
		// particular text draws only that one line. Such a text overflows for a
		// reason that belongs to the layout, and official English measured under
		// the same rule is judged identically. A text that wraps to further
		// lines is not structural: those extra lines are its own doing, so the
		// overflow is attributed to the text even in a short box.
		fd.StructuralHeight = m.LineHeight > p.Height+0.01 && len(m.Lines) <= 1
	}
	for _, r := range m.Missing {
		fd.MissingGlyphs = append(fd.MissingGlyphs, string(r))
	}
	return fd, nil
}

// Report is an ordered collection of findings.
type Report struct {
	Findings []Finding `json:"findings"`
}

// Add appends a finding.
func (r *Report) Add(f Finding) { r.Findings = append(r.Findings, f) }

// Sort orders findings by layout and pane for stable output.
func (r *Report) Sort() {
	sort.SliceStable(r.Findings, func(i, j int) bool {
		a, b := r.Findings[i], r.Findings[j]
		if a.Layout != b.Layout {
			return a.Layout < b.Layout
		}
		if a.Pane != b.Pane {
			return a.Pane < b.Pane
		}
		return a.Label < b.Label
	})
}

// Overflows counts findings with a width or height overflow.
func (r *Report) Overflows() int {
	n := 0
	for _, f := range r.Findings {
		if f.WidthOverflow || f.HeightOverflow || f.Truncated {
			n++
		}
	}
	return n
}

// TextOverflows counts findings whose overflow the string is responsible for,
// excluding boxes too short for a single line of their own font.
func (r *Report) TextOverflows() int {
	n := 0
	for _, f := range r.Findings {
		if f.TextOverflow() {
			n++
		}
	}
	return n
}
