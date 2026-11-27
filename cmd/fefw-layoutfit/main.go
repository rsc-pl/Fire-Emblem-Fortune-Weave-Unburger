// Command fefw-layoutfit measures translated UI strings against the text boxes
// declared in BFLYT layout files, using the glyph metrics of BFFNT fonts.
//
// It reports, per message and text box, the widest line and the used height as
// a fraction of the box, and flags width, height and truncation overflows. The
// command is read-only: it accepts decompressed layout, font and message files
// and prints a report.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"fefw/internal/layoutfit"
	"fefw/internal/msbt"
)

type pairs struct{ items []string }

func (p *pairs) String() string { return strings.Join(p.items, ",") }
func (p *pairs) Set(v string) error {
	p.items = append(p.items, v)
	return nil
}

func (p *pairs) mapOf(context string) (map[string]string, error) {
	out := map[string]string{}
	for _, item := range p.items {
		i := strings.IndexByte(item, '=')
		if i <= 0 {
			return nil, fmt.Errorf("%s: want name=value, got %q", context, item)
		}
		out[strings.TrimSpace(item[:i])] = item[i+1:]
	}
	return out, nil
}

func main() {
	var fontPairs, binds, texts pairs
	var fontDir, msbtPath, textsJSON, defaultFont string
	var expansion, numberPlaceholder string
	var asJSON, verbose bool
	flag.Var(&fontPairs, "font", "register a font as name=file (repeatable)")
	flag.Var(&binds, "bind", "measure a pane with a message: panePath=LABEL (repeatable)")
	flag.Var(&texts, "text", "define literal text for a label: LABEL=text (repeatable)")
	flag.StringVar(&fontDir, "font-dir", "", "register every *.bffnt in this directory")
	flag.StringVar(&msbtPath, "msbt", "", "MSBT file providing label text")
	flag.StringVar(&textsJSON, "texts-json", "", "JSON object of label to text, measured instead of MSBT text")
	flag.StringVar(&defaultFont, "default-font", "", "font to use for layouts that do not declare one")
	flag.StringVar(&expansion, "expansion", "strip", "dynamic tokens: strip, shortest or longest")
	flag.StringVar(&numberPlaceholder, "number-placeholder", "", "substitute for numeric argument tags (default 0 / 9999 per mode)")
	flag.BoolVar(&asJSON, "json", false, "print a JSON report")
	flag.BoolVar(&verbose, "v", false, "list skipped panes on stderr")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s [flags] layout.bflyt [layout.bflyt ...]\n\n", filepath.Base(os.Args[0]))
		fmt.Fprint(os.Stderr, "Measures message text against the text boxes declared in BFLYT layouts.\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	mode, err := layoutfit.ParseExpansionMode(expansion)
	if err != nil {
		fail(err)
	}
	measureOpt := layoutfit.MeasureOptions{Expansion: mode, NumberPlaceholder: numberPlaceholder}

	fonts := layoutfit.NewFontSet()
	if fontDir != "" {
		entries, err := os.ReadDir(fontDir)
		if err != nil {
			fail(err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".bffnt") {
				continue
			}
			loadFont(fonts, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())), filepath.Join(fontDir, e.Name()))
		}
	}
	fontMap, err := fontPairs.mapOf("-font")
	if err != nil {
		fail(err)
	}
	for name, path := range fontMap {
		loadFont(fonts, name, path)
	}
	bindMap, err := binds.mapOf("-bind")
	if err != nil {
		fail(err)
	}
	textMap, err := texts.mapOf("-text")
	if err != nil {
		fail(err)
	}
	if textsJSON != "" {
		data, err := os.ReadFile(textsJSON)
		if err != nil {
			fail(err)
		}
		decoded := map[string]string{}
		if err := json.Unmarshal(data, &decoded); err != nil {
			fail(fmt.Errorf("%s: %w", textsJSON, err))
		}
		for k, v := range decoded {
			if _, ok := textMap[k]; !ok {
				textMap[k] = v
			}
		}
	}
	if msbtPath != "" {
		fromMSBT, err := readMSBT(msbtPath)
		if err != nil {
			fail(err)
		}
		for k, v := range fromMSBT {
			if _, ok := textMap[k]; !ok {
				textMap[k] = v
			}
		}
	}
	if len(textMap) == 0 && len(bindMap) == 0 {
		fmt.Fprintln(os.Stderr, "note: no -msbt or -text given, only statically labelled panes are checked")
	}

	var report layoutfit.Report
	warnings := 0
	for _, path := range flag.Args() {
		data, err := os.ReadFile(path)
		if err != nil {
			fail(err)
		}
		layout, err := layoutfit.ParseLayout(data)
		if err != nil {
			fail(fmt.Errorf("%s: %w", path, err))
		}
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		for _, pane := range layout.Panes {
			label := pane.Label
			if bound, ok := bindMap[pane.Path]; ok {
				label = bound
			} else if bound, ok := bindMap[pane.Name]; ok {
				label = bound
			}
			if label == "" {
				if verbose {
					fmt.Fprintf(os.Stderr, "skip %s %s: no label\n", name, pane.Path)
				}
				continue
			}
			text, ok := textMap[label]
			if !ok {
				warnings++
				fmt.Fprintf(os.Stderr, "warning: %s %s: label %q has no text\n", name, pane.Path, label)
				continue
			}
			if pane.FontName == "" {
				pane.FontName = defaultFont
			}
			finding, err := layoutfit.CheckWithOptions(name, pane, label, text, fonts, measureOpt)
			if err != nil {
				warnings++
				fmt.Fprintf(os.Stderr, "warning: %s %s: %v\n", name, pane.Path, err)
				continue
			}
			report.Add(finding)
		}
	}
	report.Sort()

	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report.Findings); err != nil {
			fail(err)
		}
	} else {
		printTable(report)
	}
	if warnings > 0 {
		fmt.Fprintf(os.Stderr, "%d message(s) or pane(s) skipped\n", warnings)
	}
	if n := structuralCount(report); n > 0 {
		fmt.Fprintf(os.Stderr, "note: %d result(s) overflow only because the box is shorter than one line of its own font (structural, not text-specific)\n", n)
	}
	if report.Overflows() > 0 {
		os.Exit(1)
	}
}

// structuralCount counts findings whose box cannot hold a single line of its own
// font. Those overflow for every string, so they are called out separately while
// still contributing to the conservative exit status.
func structuralCount(r layoutfit.Report) int {
	n := 0
	for _, f := range r.Findings {
		if f.StructuralHeight && f.HeightOverflow && !f.WidthOverflow && !f.Truncated {
			n++
		}
	}
	return n
}

// statusWithStructure marks a finding whose only overflow is the box being
// shorter than one line, so a reader does not attribute it to the string.
func statusWithStructure(f layoutfit.Finding) string {
	status := f.Status()
	if f.StructuralHeight && f.HeightOverflow && !f.WidthOverflow && !f.Truncated {
		return status + " (box shorter than one line)"
	}
	return status
}

func loadFont(set *layoutfit.FontSet, name, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		fail(err)
	}
	font, err := layoutfit.ParseFont(data)
	if err != nil {
		fail(fmt.Errorf("%s: %w", path, err))
	}
	font.Name = name
	set.Add(font)
}

// readMSBT returns label -> reviewable text for every labelled entry.
func readMSBT(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	file, err := msbt.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if file.LBL1 == nil || file.TXT2 == nil {
		return nil, fmt.Errorf("%s: MSBT has no LBL1 or TXT2 section", path)
	}
	out := map[string]string{}
	for index, labels := range file.LBL1.ByIndex {
		if int(index) >= len(file.TXT2.Strings) {
			continue
		}
		text, _, err := msbt.EncodeText(file.TXT2.Strings[index])
		if err != nil {
			return nil, fmt.Errorf("%s: entry %d: %w", path, index, err)
		}
		for _, label := range labels {
			out[label] = text
		}
	}
	return out, nil
}

func printTable(r layoutfit.Report) {
	headers := []string{"layout", "pane", "label", "font", "size", "box", "lines", "width", "natural", "height", "status"}
	rows := make([][]string, 0, len(r.Findings))
	for _, f := range r.Findings {
		rows = append(rows, []string{
			f.Layout,
			f.Pane,
			f.Label,
			f.Font,
			fmt.Sprintf("%.2f", f.FontSize),
			fmt.Sprintf("%.1fx%.1f", f.Width, f.Height),
			fmt.Sprintf("%d", len(f.Lines)),
			fmt.Sprintf("%.1f (%.1f%%)", f.MaxLineWidth, f.WidthPercent()),
			fmt.Sprintf("%.1f", f.NaturalWidth),
			fmt.Sprintf("%.1f (%.1f%%)", f.UsedHeight, f.HeightPercent()),
			statusWithStructure(f),
		})
	}
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}
	for _, row := range rows {
		for i, cell := range row {
			if len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}
	line := func(cells []string) {
		var b strings.Builder
		for i, cell := range cells {
			if i > 0 {
				b.WriteString("  ")
			}
			b.WriteString(cell)
			if i < len(cells)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-len(cell)))
			}
		}
		fmt.Println(strings.TrimRight(b.String(), " "))
	}
	line(headers)
	for _, row := range rows {
		line(row)
	}
	fmt.Printf("\n%d result(s), %d overflow(s)\n", len(r.Findings), r.Overflows())
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "fefw-layoutfit: %v\n", err)
	os.Exit(2)
}
