package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// parseFPS60IPS decodes a plain IPS32 image into records keyed by uncompressed
// archive offset. Run-length records are rejected; the artifact does not use
// them.
func parseFPS60IPS(data []byte) (offsets []uint32, payloads [][]byte, err error) {
	if len(data) < 9 || !bytes.Equal(data[:5], []byte("IPS32")) {
		return nil, nil, fmt.Errorf("not an IPS32 image")
	}
	p := 5
	for {
		if p+4 <= len(data) && bytes.Equal(data[p:p+4], []byte("EEOF")) {
			p += 4
			break
		}
		if p+6 > len(data) {
			return nil, nil, fmt.Errorf("truncated record header at 0x%x", p)
		}
		off := uint32(data[p])<<24 | uint32(data[p+1])<<16 | uint32(data[p+2])<<8 | uint32(data[p+3])
		n := int(data[p+4])<<8 | int(data[p+5])
		p += 6
		if n == 0 {
			return nil, nil, fmt.Errorf("run-length record at 0x%x is not supported", p-6)
		}
		if p+n > len(data) {
			return nil, nil, fmt.Errorf("truncated record payload at 0x%x", p)
		}
		offsets = append(offsets, off)
		payloads = append(payloads, append([]byte(nil), data[p:p+n]...))
		p += n
	}
	if p != len(data) {
		return nil, nil, fmt.Errorf("trailing bytes after terminator: %d", len(data)-p)
	}
	return offsets, payloads, nil
}

func TestFPS60PlanLayout(t *testing.T) {
	repls := fps60Replacements()
	wantVaddrs := []uint32{
		0x005d18c, 0x007bf1ac, 0x0180ef24, 0x0180ef44, 0x0180f348,
		0x0180f3e8, 0x0180f3f4, 0x0180f404, 0x0181077c,
	}
	wantLens := []int{4, 4, 4, 44, 4, 4, 4, 4, 4}
	if len(repls) != len(wantVaddrs) {
		t.Fatalf("plan has %d records, want %d", len(repls), len(wantVaddrs))
	}
	for i, r := range repls {
		if r.vaddr != wantVaddrs[i] {
			t.Fatalf("record %d vaddr = 0x%x, want 0x%x", i+1, r.vaddr, wantVaddrs[i])
		}
		if len(r.repl) != wantLens[i] {
			t.Fatalf("record %d length = %d, want %d", i+1, len(r.repl), wantLens[i])
		}
		if len(r.original) != len(r.repl) {
			t.Fatalf("record %d original/replacement length mismatch", i+1)
		}
		if i > 0 && repls[i-1].vaddr+uint32(len(repls[i-1].repl)) > r.vaddr {
			t.Fatalf("records overlap at record %d (0x%x)", i+1, r.vaddr)
		}
	}
	if err := validateFPS60Plan(repls); err != nil {
		t.Fatalf("plan validation: %v", err)
	}
	data := buildFPS60IPS(repls)
	if len(data) != 139 {
		t.Fatalf("artifact size = %d, want 139", len(data))
	}
	offsets, payloads, err := parseFPS60IPS(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(offsets) != len(repls) {
		t.Fatalf("parsed %d records, want %d", len(offsets), len(repls))
	}
	for i := range repls {
		if offsets[i] != 0x100+repls[i].vaddr {
			t.Fatalf("record %d offset = 0x%x, want 0x%x", i+1, offsets[i], 0x100+repls[i].vaddr)
		}
		if !bytes.Equal(payloads[i], repls[i].repl) {
			t.Fatalf("record %d payload mismatch", i+1)
		}
	}
	if !bytes.Equal(data[len(data)-4:], []byte("EEOF")) {
		t.Fatal("artifact lost the IPS32 terminator")
	}
}

// TestFPS60RecordBytes pins every original and replacement byte. A record that
// does not match the authenticated image must never be shipped.
func TestFPS60RecordBytes(t *testing.T) {
	want := map[uint32][2]string{
		fps60CapVaddr:            {fps60CapOrigHex, fps60CapReplHex},
		fps60DisplayRateVaddr:    {fps60DisplayOrigHex, fps60DisplayReplHex},
		fps60FloorVaddr:          {fps60FloorOrigHex, fps60FloorReplHex},
		fps60GateVaddr:           {fps60GateOrigHex, fps60GateReplHex},
		fps60MeasuredPathVaddr:   {fps60MeasuredPathOrig, fps60MeasuredPathRepl},
		fps60ScaleVaddrPrimary:   {fps60ScaleOrigHex, fps60ScaleReplHex},
		fps60FixedStepVaddr:      {fps60FixedStepOrigHex, fps60FixedStepReplHex},
		fps60ScaleVaddrOverride:  {fps60ScaleOrigHex, fps60ScaleReplHex},
		fps60AccumulatorInitAddr: {fps60AccumInitOrigHex, fps60AccumInitReplHex},
	}
	for _, r := range fps60Replacements() {
		w, ok := want[r.vaddr]
		if !ok {
			t.Fatalf("unexpected record at 0x%x", r.vaddr)
		}
		if got := hex.EncodeToString(r.original); got != w[0] {
			t.Fatalf("record 0x%x original = %s, want %s", r.vaddr, got, w[0])
		}
		if got := hex.EncodeToString(r.repl); got != w[1] {
			t.Fatalf("record 0x%x replacement = %s, want %s", r.vaddr, got, w[1])
		}
	}
}

// TestFPS60DisplayRateExactWords checks both encodings of the display-rate
// record: mov w9, #30 -> mov w9, #60. Only the 16-bit immediate may differ; the
// store that follows must keep writing the display-rate field.
func TestFPS60DisplayRateExactWords(t *testing.T) {
	orig, err := hex.DecodeString(fps60DisplayOrigHex)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(orig); got != 0x528003c9 {
		t.Fatalf("display-rate original word = 0x%08x, want 0x528003c9 (mov w9, #30)", got)
	}
	repl, err := hex.DecodeString(fps60DisplayReplHex)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.LittleEndian.Uint32(repl); got != 0x52800789 {
		t.Fatalf("display-rate replacement word = 0x%08x, want 0x52800789 (mov w9, #60)", got)
	}
	if got, want := binary.LittleEndian.Uint16(repl[2:]), binary.LittleEndian.Uint16(orig[2:]); got != want {
		t.Fatalf("replacement changed the MOVZ opcode halfword: %04x != %04x", got, want)
	}
}

// TestFPS60GateTargetsModuleFlag proves the corrected ADRP really resolves to
// the step flag inside the module, not to the out-of-image page produced by a
// PC=0 encoding.
func TestFPS60GateTargetsModuleFlag(t *testing.T) {
	repl := fps60Hex(fps60GateReplHex)
	adrp := binary.LittleEndian.Uint32(repl[0:4])
	if got := fps60ADRPTarget(fps60GateVaddr, adrp); got+0xd2c != fps60GateFlagGlobal {
		t.Fatalf("gate ADRP page 0x%x + 0xd2c != flag 0x%x", got, fps60GateFlagGlobal)
	}
	if got := fps60ADRPTarget(fps60GateVaddr, 0xb0011529); got == 0x022a5000 {
		t.Fatal("the PC=0 encoding must not resolve to the flag page; the test encoding is wrong")
	}
}

// TestFPS60ArtifactSHA256 pins the verified delivered artifact.
func TestFPS60ArtifactSHA256(t *testing.T) {
	data := buildFPS60IPS(fps60Replacements())
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != fps60ArtifactSHA256 {
		t.Fatalf("artifact SHA-256 = %s, want %s", got, fps60ArtifactSHA256)
	}
}

func TestFPS60Deterministic(t *testing.T) {
	a := buildFPS60IPS(fps60Replacements())
	b := buildFPS60IPS(fps60Replacements())
	if !bytes.Equal(a, b) {
		t.Fatal("60 Hz plan bytes are not deterministic")
	}
}

func TestFPS60NoVoiceOverlap(t *testing.T) {
	if got := fps60VoiceOverlap(fps60Replacements()); len(got) != 0 {
		t.Fatalf("60 Hz plan overlaps voice records: %v", got)
	}
}

// TestFPS60OverlapDetection proves the overlap check is live: moving any record
// onto a voice-patch address must be reported.
func TestFPS60OverlapDetection(t *testing.T) {
	var voiceAddr uint32
	if len(voiceExeFSReplacements) == 0 {
		t.Fatal("no voice records to test against")
	}
	voiceAddr = voiceExeFSReplacements[0].vaddr
	probe := []fps60Record{{
		name:     "overlap probe",
		vaddr:    voiceAddr,
		original: []byte{0, 0, 0, 0},
		repl:     []byte{1, 2, 3, 4},
	}}
	got := fps60VoiceOverlap(probe)
	if len(got) != 1 {
		t.Fatalf("overlap check reported %v, want one overlap at 0x%x", got, voiceAddr)
	}
}

// TestFPS60PlanRejectsEdits keeps the pinned table fail-closed.
func TestFPS60PlanRejectsEdits(t *testing.T) {
	cases := []struct {
		name   string
		mutate func([]fps60Record) []fps60Record
		want   string
	}{
		{
			name: "byte edit",
			mutate: func(rs []fps60Record) []fps60Record {
				rs[1].repl = append([]byte(nil), rs[1].repl...)
				rs[1].repl[3] ^= 0xff
				return rs
			},
			want: "does not match the pinned bytes",
		},
		{
			name: "extra record",
			mutate: func(rs []fps60Record) []fps60Record {
				return append(rs, fps60Record{
					name: "extra", vaddr: 0x01811000,
					original: []byte{0, 0, 0, 0}, repl: []byte{1, 0, 0, 0},
				})
			},
			want: "records, want",
		},
		{
			name: "no-op replacement",
			mutate: func(rs []fps60Record) []fps60Record {
				rs[2].repl = append([]byte(nil), rs[2].original...)
				return rs
			},
			want: "no-op",
		},
		{
			name: "order swap",
			mutate: func(rs []fps60Record) []fps60Record {
				rs[0], rs[1] = rs[1], rs[0]
				return rs
			},
			want: "does not match the pinned bytes",
		},
		{
			name: "gate opcode edit",
			mutate: func(rs []fps60Record) []fps60Record {
				rs[3].repl = append([]byte(nil), rs[3].repl...)
				rs[3].repl[0] ^= 0x01
				return rs
			},
			want: "does not match the pinned bytes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := fps60Replacements()
			err := validateFPS60Plan(tc.mutate(rs))
			if err == nil {
				t.Fatalf("mutated plan was accepted, want error containing %q", tc.want)
			}
			if !bytes.Contains([]byte(err.Error()), []byte(tc.want)) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestFPS60WrongImageFailsClosed(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "src")
	if err := os.MkdirAll(filepath.Join(root, "exefs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "exefs", "main"), make([]byte, fps60SourceSize), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BuildFPS60ExeFSPatch(Config{SourceRoot: root}); err == nil {
		t.Fatal("builder accepted a zero-filled image")
	}
	short := filepath.Join(dir, "short")
	if err := os.MkdirAll(filepath.Join(short, "exefs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(short, "exefs", "main"), make([]byte, 16), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BuildFPS60ExeFSPatch(Config{SourceRoot: short}); err == nil {
		t.Fatal("builder accepted a truncated image")
	}
	if _, _, err := BuildFPS60ExeFSPatch(Config{SourceRoot: filepath.Join(dir, "missing")}); err == nil {
		t.Fatal("builder accepted a missing image")
	}
}

// fps60DecompressedText authenticates and decompresses the private staged
// exefs/main. It is only used by the opt-in live tests.
func fps60DecompressedText(t *testing.T) []byte {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Join(root, ".local", "_incoming", "fefw-original-sources")
	if env := os.Getenv("FEFW_FPS_SOURCE_ROOT"); env != "" {
		sourceRoot = env
	}
	mainPath := filepath.Join(sourceRoot, "exefs", "main")
	script := filepath.Join(root, ".local", "technical", "tools", "fefw-re-2026-11-21", "nso_extract.py")
	pylib := filepath.Join(root, ".local", "work", "undub", "pylib")
	for _, p := range []string{mainPath, script, pylib} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("live evidence prerequisite missing: %s: %v", p, err)
		}
	}
	out := t.TempDir()
	cmd := exec.CommandContext(context.Background(), "python3", script, mainPath, out)
	cmd.Env = append(os.Environ(), "PYTHONPATH="+pylib)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("decompress exefs/main: %v\n%s", err, combined)
	}
	text, err := os.ReadFile(filepath.Join(out, "text.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(text); hex.EncodeToString(got[:]) != fps60TextSHA256 {
		t.Fatalf("decompressed .text SHA-256 = %x", got)
	}
	return text
}

// TestFPS60OriginalsLive verifies every original against the authenticated
// decompressed image, plus the five-word display-rate init sequence.
func TestFPS60OriginalsLive(t *testing.T) {
	if os.Getenv("FEFW_FPS_LIVE") != "1" {
		t.Skip("set FEFW_FPS_LIVE=1 to authenticate and decompress the private staged exefs/main")
	}
	text := fps60DecompressedText(t)
	for _, r := range fps60Replacements() {
		start := int(r.vaddr)
		end := start + len(r.original)
		if end > len(text) {
			t.Fatalf("record 0x%x lies outside .text", r.vaddr)
		}
		if got := hex.EncodeToString(text[start:end]); got != hex.EncodeToString(r.original) {
			t.Fatalf("record 0x%x (%s) original = %s, want %s",
				r.vaddr, r.name, got, hex.EncodeToString(r.original))
		}
	}
	wantWords := []struct {
		vaddr uint32
		word  uint32
		note  string
	}{
		{0x007bf1ac, 0x528003c9, "mov w9, #30"},
		{0x007bf1b4, 0xf000d128, "adrp x8, 0x21e6000"},
		{0x007bf1b8, 0x91036108, "add x8, x8, #0xd8"},
		{0x007bf1bc, 0xf9400108, "ldr x8, [x8]"},
		{0x007bf1c0, 0xb901dd09, "str w9, [x8, #0x1dc]"},
	}
	for _, w := range wantWords {
		if w.vaddr+4 > uint32(len(text)) {
			t.Fatalf("0x%x lies outside .text", w.vaddr)
		}
		if got := binary.LittleEndian.Uint32(text[w.vaddr:]); got != w.word {
			t.Fatalf("0x%x = 0x%08x, want 0x%08x (%s)", w.vaddr, got, w.word, w.note)
		}
	}
}

// TestFPS60RebuildMatchesArchivedLive rebuilds from the staged image and
// compares the bytes with the delivered artifact. Set FEFW_FPS_ARTIFACT to the
// archived IPS path; without it only the embedded SHA-256 pin is checked.
func TestFPS60RebuildMatchesArchivedLive(t *testing.T) {
	if os.Getenv("FEFW_FPS_LIVE") != "1" {
		t.Skip("set FEFW_FPS_LIVE=1 to rebuild from the private staged exefs/main")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Join(root, ".local", "_incoming", "fefw-original-sources")
	if env := os.Getenv("FEFW_FPS_SOURCE_ROOT"); env != "" {
		sourceRoot = env
	}
	patch, data, err := BuildFPS60ExeFSPatch(Config{SourceRoot: sourceRoot})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if patch.SHA256 != fps60ArtifactSHA256 {
		t.Fatalf("builder SHA-256 = %s, want %s", patch.SHA256, fps60ArtifactSHA256)
	}
	if patch.Size != 139 || len(patch.Targets) != 9 {
		t.Fatalf("artifact = %d bytes, %d records; want 139 bytes, 9 records", patch.Size, len(patch.Targets))
	}
	t.Logf("rebuilt artifact: %d bytes, %d records, sha256=%s", len(data), len(patch.Targets), patch.SHA256)
	archived := os.Getenv("FEFW_FPS_ARTIFACT")
	if archived == "" {
		t.Log("FEFW_FPS_ARTIFACT not set; embedded SHA-256 pin checked only")
		return
	}
	want, err := os.ReadFile(archived)
	if err != nil {
		t.Fatalf("read archived artifact: %v", err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("rebuilt bytes differ from %s (rebuilt %d bytes, archived %d)", archived, len(data), len(want))
	}
	sum := sha256.Sum256(want)
	if got := hex.EncodeToString(sum[:]); got != fps60ArtifactSHA256 {
		t.Fatalf("archived artifact SHA-256 = %s, want %s", got, fps60ArtifactSHA256)
	}
}

// TestFPS60WriteDeterministicLive writes the artifact to a temporary directory
// and re-reads it, proving the writer's SHA verification.
func TestFPS60WriteDeterministicLive(t *testing.T) {
	if os.Getenv("FEFW_FPS_LIVE") != "1" {
		t.Skip("set FEFW_FPS_LIVE=1 to build and write the artifact")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Join(root, ".local", "_incoming", "fefw-original-sources")
	if env := os.Getenv("FEFW_FPS_SOURCE_ROOT"); env != "" {
		sourceRoot = env
	}
	patch, data, err := BuildFPS60ExeFSPatch(Config{SourceRoot: sourceRoot})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	dst, err := WriteFPSExeFSPatch(t.TempDir(), patch, data)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("written artifact differs from built bytes")
	}
}
