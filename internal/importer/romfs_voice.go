package importer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// RomFS voice-language table identity.
//
// The game ships one path table per voice language:
//
//	romfs/Sound/V_EN.bin
//	romfs/Sound/V_JP.bin
//
// Both files are a bitwise-inverted list of (label, stream path) records.
// A LayeredFS mod can override only the English table and keep every English
// label while pointing its path at the Japanese stream, so the runtime still
// resolves the same label but loads Japanese audio. This does not depend on
// ExeFS code patching.
const (
	voiceTableENPath = "romfs/Sound/V_EN.bin"
	voiceTableJPPath = "romfs/Sound/V_JP.bin"

	voiceTableENSize   = 6032357
	voiceTableENSHA256 = "76fbe3043c5ce5471ff9fe280621aa93a5ee5789e5b2d921b6809f52ce024050"
	voiceTableJPSize   = 6061044
	voiceTableJPSHA256 = "bf7dd5d80b42c012bfddf2a8daa83952a4e6d2f85349f98ca0fbe1b0d98fc2f8"

	voiceTableFormat = "fefw-voice-path-table-v1"
	voiceTableTarget = "romfs/Sound/V_EN.bin"

	voiceTableMarkerNormal = 0xfe
	voiceTableMarkerAltF9  = 0xf9
	voiceTableMarkerAltFD  = 0xfd
)

// VoiceTablePatch is the deterministic romfs-level Japanese-voice overlay.
type VoiceTablePatch struct {
	Path                 string   `json:"path"`
	SourcePath           string   `json:"source_path"`
	SourceSHA256         string   `json:"source_sha256"`
	SourceSize           int64    `json:"source_size"`
	JapaneseSourcePath   string   `json:"japanese_source_path"`
	JapaneseSourceSHA256 string   `json:"japanese_source_sha256"`
	JapaneseSourceSize   int64    `json:"japanese_source_size"`
	Format               string   `json:"format"`
	Entries              int      `json:"entries"`
	Mapped               int      `json:"mapped_entries"`
	Unmapped             int      `json:"unmapped_entries"`
	UnmappedExamples     []string `json:"unmapped_examples,omitempty"`
	SHA256               string   `json:"sha256"`
	Size                 int64    `json:"size"`
}

type voiceTableEntry struct {
	marker    byte
	labelFrom int
	labelTo   int
	pathFrom  int
	pathTo    int
}

// xorVoiceTable reverses the one-byte obfuscation used by the shipped tables.
// XOR is its own inverse, so the same helper encodes the rewritten table.
func xorVoiceTable(in []byte) []byte {
	out := make([]byte, len(in))
	for i, b := range in {
		out[i] = b ^ 0xff
	}
	return out
}

func isVoiceTableMarker(b byte) bool {
	return b == voiceTableMarkerNormal || b == voiceTableMarkerAltF9 || b == voiceTableMarkerAltFD
}

// parseVoiceTable parses the shipped record layout without normalising it:
//
//	<marker> label 0xff path 0xff [<marker> 0xff label ...]
//
// The first record starts immediately after the marker; later records are
// introduced by marker + 0xff. A final marker followed by 0xff and empty
// fields terminates the list. The parser keeps byte ranges so a rewrite can
// change only path payloads and preserve every marker and separator byte.
func parseVoiceTable(logical []byte) ([]voiceTableEntry, error) {
	if len(logical) == 0 {
		return nil, fmt.Errorf("voice table is empty")
	}
	if !isVoiceTableMarker(logical[0]) {
		return nil, fmt.Errorf("voice table does not start with a known marker: 0x%02x", logical[0])
	}
	var entries []voiceTableEntry
	marker := logical[0]
	i := 1
	for {
		if i >= len(logical) {
			break
		}
		if !isVoiceTableMarker(marker) {
			return nil, fmt.Errorf("voice table record %d has unknown marker 0x%02x", len(entries), marker)
		}
		labelFrom := i
		labelSep := bytes.IndexByte(logical[i:], 0xff)
		if labelSep < 0 {
			return nil, fmt.Errorf("voice table record %d has no label terminator", len(entries))
		}
		labelTo := i + labelSep
		i = labelTo + 1
		if labelTo == labelFrom {
			// Empty label terminates the list.
			break
		}
		pathFrom := i
		pathSep := bytes.IndexByte(logical[i:], 0xff)
		if pathSep < 0 {
			return nil, fmt.Errorf("voice table record %d has no path terminator", len(entries))
		}
		pathTo := i + pathSep
		i = pathTo + 1
		if pathTo == pathFrom {
			return nil, fmt.Errorf("voice table record %d has an empty path", len(entries))
		}
		entries = append(entries, voiceTableEntry{
			marker:    marker,
			labelFrom: labelFrom,
			labelTo:   labelTo,
			pathFrom:  pathFrom,
			pathTo:    pathTo,
		})
		if i >= len(logical) {
			break
		}
		marker = logical[i]
		i++
		if i < len(logical) && logical[i] == 0xff {
			i++
		}
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("voice table has no records")
	}
	return entries, nil
}

func voiceLabelSuffix(label []byte, prefix string) (string, bool) {
	if !bytes.HasPrefix(label, []byte(prefix)) {
		return "", false
	}
	return string(label[len(prefix):]), true
}

func verifyVoiceTableIdentity(raw []byte, wantSize int, wantSHA string, label string) error {
	if len(raw) != wantSize {
		return fmt.Errorf("%s size mismatch: got %d, want %d", label, len(raw), wantSize)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != wantSHA {
		return fmt.Errorf("%s SHA-256 mismatch: got %s, want %s", label, got, wantSHA)
	}
	return nil
}

// BuildVoiceRomFSTable authenticates both shipped voice tables and rewrites the
// English table so its English labels resolve to the matching Japanese stream
// paths. Every byte outside a path field is preserved; the output length is
// identical to the source. A different source, a path-length change, or a
// table whose structure cannot be parsed fails closed.
func BuildVoiceRomFSTable(cfg Config, modRoot string) (*VoiceTablePatch, []byte, error) {
	modRoot = strings.TrimSpace(modRoot)
	if modRoot == "" {
		return nil, nil, fmt.Errorf("voice table patch requires the mod folder name")
	}
	enRaw, err := os.ReadFile(filepath.Join(cfg.SourceRoot, filepath.FromSlash(voiceTableENPath)))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", voiceTableENPath, err)
	}
	jpRaw, err := os.ReadFile(filepath.Join(cfg.SourceRoot, filepath.FromSlash(voiceTableJPPath)))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", voiceTableJPPath, err)
	}
	if err := verifyVoiceTableIdentity(enRaw, voiceTableENSize, voiceTableENSHA256, voiceTableENPath); err != nil {
		return nil, nil, err
	}
	if err := verifyVoiceTableIdentity(jpRaw, voiceTableJPSize, voiceTableJPSHA256, voiceTableJPPath); err != nil {
		return nil, nil, err
	}
	return buildVoiceRomFSTableFromData(enRaw, jpRaw, modRoot)
}

// buildVoiceRomFSTableFromData is the size- and hash-independent core used by
// unit tests with small synthetic tables. Production callers must use
// BuildVoiceRomFSTable, which authenticates both shipped files first.
func buildVoiceRomFSTableFromData(enRaw, jpRaw []byte, modRoot string) (*VoiceTablePatch, []byte, error) {
	enLogical := xorVoiceTable(enRaw)
	jpLogical := xorVoiceTable(jpRaw)
	enEntries, err := parseVoiceTable(enLogical)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", voiceTableENPath, err)
	}
	jpEntries, err := parseVoiceTable(jpLogical)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", voiceTableJPPath, err)
	}

	jpByLabel := make(map[string][]byte, len(jpEntries))
	for _, e := range jpEntries {
		label := jpLogical[e.labelFrom:e.labelTo]
		if _, ok := jpByLabel[string(label)]; ok {
			return nil, nil, fmt.Errorf("%s: duplicate label %q", voiceTableJPPath, label)
		}
		jpByLabel[string(label)] = jpLogical[e.pathFrom:e.pathTo]
	}

	out := append([]byte(nil), enLogical...)
	mapped := 0
	var unmapped []string
	for _, e := range enEntries {
		label := out[e.labelFrom:e.labelTo]
		voicePath := out[e.pathFrom:e.pathTo]
		if !bytes.HasPrefix(voicePath, []byte("stream/V_EN/")) {
			return nil, nil, fmt.Errorf("%s: record %q does not use an English stream path: %q",
				voiceTableENPath, label, voicePath)
		}
		suffix, ok := voiceLabelSuffix(label, "V_EN_")
		if !ok {
			return nil, nil, fmt.Errorf("%s: record %q is not an English voice label", voiceTableENPath, label)
		}
		jpLabel := "V_JP_" + suffix
		jpPath, ok := jpByLabel[jpLabel]
		if !ok {
			// A handful of chapter/movie labels have no Japanese counterpart.
			// Keep the original path and report the gap instead of inventing
			// one or dropping the record.
			unmapped = append(unmapped, string(label))
			continue
		}
		if len(jpPath) != len(voicePath) {
			return nil, nil, fmt.Errorf("%s: path length changes for %q (%d -> %d); the table must stay byte-sized",
				voiceTableENPath, label, len(voicePath), len(jpPath))
		}
		copy(out[e.pathFrom:e.pathTo], jpPath)
		mapped++
	}

	rewritten, err := parseVoiceTable(out)
	if err != nil {
		return nil, nil, fmt.Errorf("rewritten voice table: %w", err)
	}
	if len(rewritten) != len(enEntries) {
		return nil, nil, fmt.Errorf("rewritten voice table has %d records, want %d", len(rewritten), len(enEntries))
	}
	for i := range enEntries {
		a, b := enEntries[i], rewritten[i]
		if a.marker != b.marker {
			return nil, nil, fmt.Errorf("rewritten voice table changed record %d marker", i)
		}
		if !bytes.Equal(enLogical[a.labelFrom:a.labelTo], out[b.labelFrom:b.labelTo]) {
			return nil, nil, fmt.Errorf("rewritten voice table changed record %d label", i)
		}
	}
	if mapped == 0 {
		return nil, nil, fmt.Errorf("%s: no English voice records were mapped to Japanese", voiceTableENPath)
	}

	outRaw := xorVoiceTable(out)
	if len(outRaw) != len(enRaw) {
		return nil, nil, fmt.Errorf("rewritten voice table size changed: %d -> %d", len(enRaw), len(outRaw))
	}
	// Prove non-path bytes are untouched by comparing every entry's label and
	// every byte outside the recorded path ranges.
	pathMask := make([]bool, len(enLogical))
	for _, e := range enEntries {
		for i := e.pathFrom; i < e.pathTo; i++ {
			pathMask[i] = true
		}
	}
	for i := range enLogical {
		if !pathMask[i] && enLogical[i] != out[i] {
			return nil, nil, fmt.Errorf("rewritten voice table changed a non-path byte at %d", i)
		}
	}

	sum := sha256.Sum256(outRaw)
	return &VoiceTablePatch{
		Path:                 path.Join(modRoot, voiceTableTarget),
		SourcePath:           voiceTableENPath,
		SourceSHA256:         voiceTableENSHA256,
		SourceSize:           int64(len(enRaw)),
		JapaneseSourcePath:   voiceTableJPPath,
		JapaneseSourceSHA256: voiceTableJPSHA256,
		JapaneseSourceSize:   int64(len(jpRaw)),
		Format:               voiceTableFormat,
		Entries:              len(enEntries),
		Mapped:               mapped,
		Unmapped:             len(unmapped),
		UnmappedExamples:     firstStrings(unmapped, 12),
		SHA256:               hex.EncodeToString(sum[:]),
		Size:                 int64(len(outRaw)),
	}, outRaw, nil
}

func firstStrings(in []string, n int) []string {
	if len(in) <= n {
		return in
	}
	return in[:n]
}

// isRawModPath reports whether p is one of the byte-for-byte overlay files that
// the build may place inside the mod folder: the romfs voice table, the ExeFS
// IPS patch or the rebuilt title texture archive. Everything else in the
// archive is compressed MSBT.
func isRawModPath(modRoot, p string) bool {
	if p == path.Join(modRoot, voiceTableTarget) {
		return true
	}
	if p == path.Join(modRoot, titleTextureModRelPath) {
		return true
	}
	return p == voiceExeFSInstallPath(modRoot, voiceExeFSBuildID)
}
