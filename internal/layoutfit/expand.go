package layoutfit

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"fefw/internal/msbt"
)

// ExpansionMode controls how dynamic LMS tokens are treated before a string is
// measured.
//
// The corpus stores several kinds of dynamic token whose drawn width changes at
// runtime: numeric argument tags (group 1), whose decimal digits are supplied by
// the game; proper-noun argument tags (group 2), which stand in for a unit,
// facility or squad name; plural and paired-form selector tags (groups 4 and 5),
// which carry an ordered list of forms and whose selected form depends on a
// runtime value; and date argument tags (group 7), drawn as a month and day. A
// static fit check cannot know the runtime arguments, so it measures a range: the
// narrowest and the widest selector form, and the shortest and longest
// placeholders. Every other tag group (markup, ruby spans, control codes) is
// zero-width and is removed.
type ExpansionMode int

const (
	// ExpandStrip removes every dynamic token. This is the historical
	// behaviour of Measure and Sanitize.
	ExpandStrip ExpansionMode = iota
	// ExpandShortest substitutes the narrowest plural form and the shortest
	// numeric placeholder.
	ExpandShortest
	// ExpandLongest substitutes the widest plural form and the longest
	// numeric placeholder.
	ExpandLongest
)

// Default numeric placeholders used when MeasureOptions.NumberPlaceholder is
// empty. A count is an upper bound, not a known value; "9999" is used as a
// four-digit ceiling and is reported with every measurement that relies on it.
const (
	DefaultShortNumberPlaceholder = "0"
	DefaultLongNumberPlaceholder  = "9999"
)

// String returns the command-line spelling of the mode.
func (m ExpansionMode) String() string {
	switch m {
	case ExpandShortest:
		return "shortest"
	case ExpandLongest:
		return "longest"
	default:
		return "strip"
	}
}

// ParseExpansionMode parses a command-line spelling.
func ParseExpansionMode(s string) (ExpansionMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "strip", "":
		return ExpandStrip, nil
	case "shortest", "short":
		return ExpandShortest, nil
	case "longest", "long":
		return ExpandLongest, nil
	default:
		return ExpandStrip, fmt.Errorf("unknown expansion mode %q (want strip, shortest or longest)", s)
	}
}

// MeasureOptions configures dynamic-token expansion.
type MeasureOptions struct {
	Expansion ExpansionMode
	// NumberPlaceholder replaces a group-1 numeric argument tag. When empty,
	// the mode default is used (see DefaultShortNumberPlaceholder and
	// DefaultLongNumberPlaceholder).
	NumberPlaceholder string
}

func (o MeasureOptions) normalized() MeasureOptions {
	if o.Expansion != ExpandShortest && o.Expansion != ExpandLongest {
		o.Expansion = ExpandStrip
	}
	if o.Expansion == ExpandStrip {
		o.NumberPlaceholder = ""
		return o
	}
	if o.NumberPlaceholder == "" {
		if o.Expansion == ExpandLongest {
			o.NumberPlaceholder = DefaultLongNumberPlaceholder
		} else {
			o.NumberPlaceholder = DefaultShortNumberPlaceholder
		}
	}
	return o
}

// namePlaceholder is the substitute for a proper-noun argument tag (group 2).
// The narrowest value the game can supply is a two-letter name, the widest a
// long compound one; a fixed word-like token keeps the measurement an upper
// bound without pretending to know the runtime value.
func (o MeasureOptions) namePlaceholder() string {
	if o.Expansion == ExpandShortest {
		return "NN"
	}
	return "Nonomiya"
}

// datePlaceholder is the substitute for a date argument tag (group 7). The
// surface form is a month name followed by a day number, so the longest pass
// uses a long month name and a two-digit day.
func (o MeasureOptions) datePlaceholder() string {
	if o.Expansion == ExpandShortest {
		return "1 1"
	}
	return "September 29"
}

// HasDynamicTokens reports whether text carries a token whose drawn width
// depends on a runtime argument, so a caller knows whether a shortest/longest
// pair is needed instead of a single strip pass. Group 1 (number), 2 (proper
// noun), 4 and 5 (selectors) and 7 (date) all qualify; markup and control
// tokens do not.
func HasDynamicTokens(text string) bool {
	for i := 0; i < len(text); {
		rel := strings.Index(text[i:], "<#TAG:")
		if rel < 0 {
			return false
		}
		start := i + rel
		end := strings.IndexByte(text[start:], '>')
		if end < 0 {
			return false
		}
		token := text[start : start+end+1]
		if group, _, _, ok := parseTagToken(token); ok {
			switch group {
			case 1, 2, 4, 5, 7:
				return true
			}
		}
		i = start + end + 1
	}
	return false
}

// ResolveText expands or strips the dynamic tokens in text so that the result
// can be measured. The returned warnings describe tokens that could not be
// decoded; those tokens are removed, so the measurement stays an upper bound
// instead of failing. f may be nil only when Expansion is ExpandStrip.
func ResolveText(f *Font, text string, pane TextPane, opt MeasureOptions) (string, []string) {
	opt = opt.normalized()
	var b strings.Builder
	var warnings []string
	for i := 0; i < len(text); {
		if !strings.HasPrefix(text[i:], "<#") {
			b.WriteByte(text[i])
			i++
			continue
		}
		rel := strings.IndexByte(text[i:], '>')
		if rel < 0 {
			b.WriteByte(text[i])
			i++
			continue
		}
		token := text[i : i+rel+1]
		i += rel + 1

		switch {
		case strings.HasPrefix(token, "<#LIT:") && len(token) == 9:
			if v, err := hex.DecodeString(token[6:8]); err == nil {
				b.Write(v)
			} else {
				warnings = append(warnings, fmt.Sprintf("literal token %q has invalid hex", token))
			}
		case strings.HasPrefix(token, "<#TAG:"):
			group, _, payload, ok := parseTagToken(token)
			if !ok {
				warnings = append(warnings, fmt.Sprintf("malformed tag token %q", token))
				continue
			}
			switch group {
			case 1:
				if opt.Expansion != ExpandStrip {
					b.WriteString(opt.NumberPlaceholder)
				}
			case 2:
				// A proper-noun argument (a unit, facility or squad name)
				// supplied by the game. It is drawn text, so dropping it
				// understates the width; substitute a wide placeholder.
				if opt.Expansion != ExpandStrip {
					b.WriteString(opt.namePlaceholder())
				}
			case 4:
				if opt.Expansion == ExpandStrip {
					continue
				}
				forms, err := msbt.DecodePluralSelectorPayload(payload)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("plural selector %q: %v", token, err))
					continue
				}
				b.WriteString(chooseForm(f, pane, forms, opt.Expansion))
			case 5:
				// A second form-list selector used by skill descriptions
				// ("Grants"/"Inflicts"). It shares the group-4 payload
				// encoding, so it is measured the same way instead of being
				// dropped.
				if opt.Expansion == ExpandStrip {
					continue
				}
				forms, err := msbt.DecodePluralSelectorPayload(payload)
				if err != nil {
					warnings = append(warnings, fmt.Sprintf("selector %q: %v", token, err))
					continue
				}
				b.WriteString(chooseForm(f, pane, forms, opt.Expansion))
			case 7:
				// A date argument (month and day) drawn as text.
				if opt.Expansion != ExpandStrip {
					b.WriteString(opt.datePlaceholder())
				}
			default:
				// Zero-width markup, ruby and control tags.
			}
		default:
			// <#CTRL:…>, <#TAGEND:…> and any other reviewable token: zero
			// width.
		}
	}
	return b.String(), warnings
}

// parseTagToken splits <#TAG:group:index:length:payload> into its numeric
// fields and decoded payload.
func parseTagToken(token string) (group, index uint16, payload []byte, ok bool) {
	body := strings.TrimSuffix(strings.TrimPrefix(token, "<#TAG:"), ">")
	parts := strings.Split(body, ":")
	if len(parts) != 4 {
		return 0, 0, nil, false
	}
	group, err := parseHex4(parts[0])
	if err != nil {
		return 0, 0, nil, false
	}
	index, err = parseHex4(parts[1])
	if err != nil {
		return 0, 0, nil, false
	}
	n, err := parseHex4(parts[2])
	if err != nil {
		return 0, 0, nil, false
	}
	payload, err = hex.DecodeString(parts[3])
	if err != nil || len(payload) != int(n) {
		return 0, 0, nil, false
	}
	return group, index, payload, true
}

func parseHex4(s string) (uint16, error) {
	if len(s) != 4 {
		return 0, fmt.Errorf("want 4 hex digits, got %q", s)
	}
	v, err := strconv.ParseUint(s, 16, 16)
	if err != nil {
		return 0, err
	}
	return uint16(v), nil
}

// chooseForm returns the widest or narrowest plural form for the pane. Form
// width is measured with the same advance, font-size and character-spacing
// calculation as the surrounding string, not by byte length.
func chooseForm(f *Font, pane TextPane, forms []string, mode ExpansionMode) string {
	if len(forms) == 0 {
		return ""
	}
	best := forms[0]
	bestWidth := textWidth(f, best, pane)
	for _, form := range forms[1:] {
		w := textWidth(f, form, pane)
		if (mode == ExpandLongest && w > bestWidth) || (mode == ExpandShortest && w < bestWidth) {
			best, bestWidth = form, w
		}
	}
	return best
}

// textWidth measures one run of text without wrapping. It compares dynamic
// alternatives before the final layout pass, so it does not report missing
// glyphs; the final measurement does.
func textWidth(f *Font, line string, pane TextPane) float64 {
	if f == nil || f.Height == 0 {
		return 0
	}
	units := 0
	n := 0
	for _, r := range line {
		a, _ := f.Advance(r)
		units += int(a)
		n++
	}
	w := float64(units) * pane.FontSizeX / float64(f.Height)
	if n > 1 && pane.CharSpace != 0 {
		w += pane.CharSpace * float64(n-1)
	}
	return w
}
