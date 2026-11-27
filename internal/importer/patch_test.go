package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"fefw/internal/msbt"
	"fefw/internal/zstd"
)

// ---- Fixture builders -------------------------------------------------------
//
// The tests build a real (tiny) source tree with valid MSBT, MSBP and zstd
// containers instead of mocking the importer. This exercises the same load,
// validation, reconstruction and publication paths a real build uses.

func patchTestSection(magic string, data []byte) []byte {
	var b bytes.Buffer
	b.WriteString(magic)
	var u [4]byte
	binary.LittleEndian.PutUint32(u[:], uint32(len(data)))
	b.Write(u[:])
	b.Write(make([]byte, 8))
	b.Write(data)
	for b.Len()%msbt.Align != 0 {
		b.WriteByte(0xAB)
	}
	return b.Bytes()
}

func patchTestLBL1(labels []string) []byte {
	var b bytes.Buffer
	var u [4]byte
	binary.LittleEndian.PutUint32(u[:], 1) // one hash bucket
	b.Write(u[:])
	binary.LittleEndian.PutUint32(u[:], uint32(len(labels)))
	b.Write(u[:])
	binary.LittleEndian.PutUint32(u[:], 12) // first entry after bucket table
	b.Write(u[:])
	for i, l := range labels {
		b.WriteByte(byte(len(l)))
		b.WriteString(l)
		binary.LittleEndian.PutUint32(u[:], uint32(i))
		b.Write(u[:])
	}
	return b.Bytes()
}

func patchTestTXT2(texts []string) []byte {
	var b bytes.Buffer
	var u [4]byte
	binary.LittleEndian.PutUint32(u[:], uint32(len(texts)))
	b.Write(u[:])
	off := 4 + 4*len(texts)
	for _, s := range texts {
		binary.LittleEndian.PutUint32(u[:], uint32(off))
		b.Write(u[:])
		off += len(s) + 1
	}
	for _, s := range texts {
		b.WriteString(s)
		b.WriteByte(0)
	}
	return b.Bytes()
}

func patchTestATR1(n int) []byte {
	var b bytes.Buffer
	var u [4]byte
	binary.LittleEndian.PutUint32(u[:], uint32(n))
	b.Write(u[:])
	binary.LittleEndian.PutUint32(u[:], 4)
	b.Write(u[:])
	b.Write(make([]byte, n*4))
	return b.Bytes()
}

func patchTestMSBT(texts, labels []string) []byte {
	var b bytes.Buffer
	b.WriteString(msbt.MagicMSBT)
	b.Write([]byte{0xFF, 0xFE, 0x00, 0x00, 0x00, 0x03})
	var u [4]byte
	binary.LittleEndian.PutUint16(u[:2], 5) // LBL1, ATO1, ATR1, TSY1, TXT2
	b.Write(u[:2])
	binary.LittleEndian.PutUint16(u[:2], 0)
	b.Write(u[:2])
	b.Write(make([]byte, 4)) // file size placeholder
	b.Write(make([]byte, 10))
	b.Write(patchTestSection("LBL1", patchTestLBL1(labels)))
	b.Write(patchTestSection("ATO1", make([]byte, 4)))
	b.Write(patchTestSection("ATR1", patchTestATR1(len(texts))))
	b.Write(patchTestSection("TSY1", make([]byte, len(texts)*4)))
	b.Write(patchTestSection("TXT2", patchTestTXT2(texts)))
	out := b.Bytes()
	binary.LittleEndian.PutUint32(out[18:22], uint32(len(out)))
	return out
}

func patchTestMSBP() []byte {
	out := make([]byte, 32)
	copy(out[0:8], msbt.MagicMSBP)
	copy(out[8:10], []byte{0xFF, 0xFE})
	out[12] = 0 // UTF-8
	out[13] = 4 // MSBP v4
	binary.LittleEndian.PutUint16(out[14:16], 0)
	binary.LittleEndian.PutUint32(out[18:22], uint32(len(out)))
	return out
}

type patchTestBank struct {
	Name   string
	Labels []string
	JP     []string
	EN     []string
}

type patchTestFixture struct {
	t       *testing.T
	root    string
	cfg     Config
	corp    *Corpus
	banks   []patchTestBank
	records []Record
}

// patchTestModVersion is the mod version every fixture writes to version.txt.
// Archive-name assertions use it so they cannot drift from the fixture.
const patchTestModVersion = "0.0.1-dev"

func newPatchTestFixture(t *testing.T) *patchTestFixture {
	t.Helper()
	return newPatchTestFixtureWithBanks(t, []patchTestBank{
		{
			Name:   "A",
			Labels: []string{"A0", "A1", "A2", "A3"},
			JP:     []string{"jp a0", "jp a1", "jp a2", "jp a3"},
			EN:     []string{"official a0", "official a1", "official a2", "official a3"},
		},
		{
			Name:   "B",
			Labels: []string{"B0", "B1"},
			JP:     []string{"jp b0", "jp b1"},
			EN:     []string{"official b0", "official b1"},
		},
	})
}

// newPatchTestFixtureWithBanks builds the same hermetic fixture with a custom
// bank set, so a test can reproduce the exact record id of a production bank.
func newPatchTestFixtureWithBanks(t *testing.T, banks []patchTestBank) *patchTestFixture {
	t.Helper()
	root := t.TempDir()
	fx := &patchTestFixture{
		t:    t,
		root: root,
		cfg: Config{
			ProjectRoot:     root,
			SourceRoot:      filepath.Join(root, "source"),
			TranslationsDir: filepath.Join(root, "translations"),
			EvidenceDir:     filepath.Join(root, "evidence"),
			ReportsDir:      filepath.Join(root, "reports"),
			WorkDir:         filepath.Join(root, "work"),
		},
		banks: banks,
	}
	if err := os.WriteFile(filepath.Join(root, ModVersionFileName), []byte(patchTestModVersion+"\n"), 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", ModVersionFileName, err)
	}
	fx.writeSource()
	corp, err := LoadCorpus(fx.cfg)
	if err != nil {
		t.Fatalf("load fixture corpus: %v", err)
	}
	fx.corp = corp

	ids := NewIDRegistry()
	for i := range fx.banks {
		bank := findBank(corp, fx.banks[i].Name)
		if bank == nil {
			t.Fatalf("fixture bank %s missing", fx.banks[i].Name)
		}
		recs, _, _, _, err := BuildBankRecords(*bank, nil, ids)
		if err != nil {
			t.Fatalf("build fixture records: %v", err)
		}
		for j := range recs {
			finalizePatchTestRecord(&recs[j])
		}
		fx.records = append(fx.records, recs...)
	}
	fx.writeLedger()
	return fx
}

// writeVersionFile replaces the version source for a test.
func (fx *patchTestFixture) writeVersionFile(t *testing.T, version string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fx.root, ModVersionFileName), []byte(version), 0o644); err != nil {
		t.Fatalf("write %s: %v", ModVersionFileName, err)
	}
}

func finalizePatchTestRecord(r *Record) {
	r.Function = "unclassified"
	r.Context.Speaker = EntityRef{State: "UNKNOWN", EntityID: nil, Evidence: []Evidence{}}
	r.Context.Addressee = EntityRef{State: "UNKNOWN", EntityID: nil, Evidence: []Evidence{}}
	r.Context.UsageState = "UNVERIFIED_CANDIDATE"
	r.Context.DialogueRole = RoleNarration
	r.Context.UtteranceKind = KindNarrationLine
	r.Context.SpeakerApplicable = false
	if r.Context.Alignment == "" {
		r.Context.Alignment = "ALIGNED"
	}
	if r.Context.NeighborRecordIDs == nil {
		r.Context.NeighborRecordIDs = []string{}
	}
	r.Review.Status = "UNREVIEWED"
}

func (fx *patchTestFixture) writeSource() {
	fx.t.Helper()
	for _, b := range fx.banks {
		jpDir := filepath.Join(fx.cfg.SourceRoot, "romfs", "Msg", "JPja")
		enDir := filepath.Join(fx.cfg.SourceRoot, "romfs", "Msg", "USen")
		for _, dir := range []string{jpDir, enDir} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				fx.t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(jpDir, b.Name+".msbt.zst"), zstd.Encode(patchTestMSBT(b.JP, b.Labels)), 0o644); err != nil {
			fx.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(enDir, b.Name+".msbt.zst"), zstd.Encode(patchTestMSBT(b.EN, b.Labels)), 0o644); err != nil {
			fx.t.Fatal(err)
		}
	}
	for _, dir := range []string{
		filepath.Join(fx.cfg.SourceRoot, "romfs", "Msg", "JPja"),
		filepath.Join(fx.cfg.SourceRoot, "romfs", "Msg", "USen"),
	} {
		if err := os.WriteFile(filepath.Join(dir, "Msg.msbp"), patchTestMSBP(), 0o644); err != nil {
			fx.t.Fatal(err)
		}
	}
}

func (fx *patchTestFixture) writeLedger() {
	fx.t.Helper()
	inv, err := Inventory(fx.cfg)
	if err != nil {
		fx.t.Fatal(err)
	}
	led := Ledger{
		SchemaVersion:   1,
		SourceInventory: inv.Files,
		SourceEdition:   "unit-test-fixture",
		RoundtripStatus: "VERIFIED",
		Notes:           "unit-test fixture ledger",
	}
	b, err := marshalDeterministic(led)
	if err != nil {
		fx.t.Fatal(err)
	}
	if err := os.MkdirAll(fx.cfg.EvidenceDir, 0o755); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.cfg.EvidenceDir, "SOURCE_HASH_LEDGER.json"), b, 0o644); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *patchTestFixture) record(bank string, index int) *Record {
	fx.t.Helper()
	for i := range fx.records {
		if fx.records[i].Source.Bank == bank && fx.records[i].Source.EntryIndex == index {
			return &fx.records[i]
		}
	}
	fx.t.Fatalf("fixture record %s#%d not found", bank, index)
	return nil
}

func (fx *patchTestFixture) setRealEN(bank string, index int, text *string) {
	fx.record(bank, index).Text.RealEN = text
}

// writeTranslations writes the canonical shards and manifest from the current
// records. It returns the parsed manifest and the exact bytes written.
func (fx *patchTestFixture) writeTranslations() (*Manifest, []byte) {
	fx.t.Helper()
	byBank := map[string][]Record{}
	for _, r := range fx.records {
		byBank[r.Source.Bank] = append(byBank[r.Source.Bank], r)
	}
	shards := map[string][]byte{}
	for bank, recs := range byBank {
		sort.Slice(recs, func(i, j int) bool { return recs[i].Source.EntryIndex < recs[j].Source.EntryIndex })
		b, err := marshalDeterministic(Shard{SchemaVersion: 1, Records: recs})
		if err != nil {
			fx.t.Fatal(err)
		}
		shards["unclassified/"+bank+".json"] = b
	}
	man, manBytes, err := BuildManifestFromShards(shards)
	if err != nil {
		fx.t.Fatal(err)
	}
	dir := filepath.Join(fx.cfg.TranslationsDir, "unclassified")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fx.t.Fatal(err)
	}
	for rel, b := range shards {
		if err := os.WriteFile(filepath.Join(fx.cfg.TranslationsDir, filepath.FromSlash(rel)), b, 0o644); err != nil {
			fx.t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fx.cfg.TranslationsDir, "manifest.json"), manBytes, 0o644); err != nil {
		fx.t.Fatal(err)
	}
	return man, manBytes
}

func (fx *patchTestFixture) writeOverlay(overrides []NoHonorificsOverride) string {
	fx.t.Helper()
	o := NoHonorificsOverlay{
		SchemaVersion: 1,
		Variant:       "no-honorifics",
		Base:          "canonical",
		Overrides:     overrides,
	}
	b, err := marshalDeterministic(o)
	if err != nil {
		fx.t.Fatal(err)
	}
	p := filepath.Join(fx.cfg.TranslationsDir, "variants", "no-honorifics.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		fx.t.Fatal(err)
	}
	return p
}

// ---- Assertion helpers ------------------------------------------------------

func readPatchManifest(t *testing.T, out string) PatchManifest {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "BUILD_MANIFEST.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m PatchManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return m
}

func readPatchBankTexts(t *testing.T, out string, edition EnglishEdition, bank string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(out, PatchModDir(edition), "romfs", "Msg", "USen", bank+".msbt.zst"))
	if err != nil {
		t.Fatalf("read %s overlay: %v", bank, err)
	}
	dec, err := DecompressZstd(raw)
	if err != nil {
		t.Fatalf("decompress %s overlay: %v", bank, err)
	}
	f, err := msbt.Parse(dec)
	if err != nil {
		t.Fatalf("parse %s overlay: %v", bank, err)
	}
	if f.TXT2 == nil {
		t.Fatalf("%s overlay has no TXT2", bank)
	}
	outTexts := make([]string, len(f.TXT2.Strings))
	for i := range f.TXT2.Strings {
		outTexts[i] = string(f.TXT2.Strings[i])
	}
	return outTexts
}

func patchTestErrors(res *PatchResult) string {
	if res == nil {
		return ""
	}
	return strings.Join(res.Errors, " | ")
}

func assertNoPatchTempFiles(t *testing.T, out string) {
	t.Helper()
	err := filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".tmp-patch") {
			t.Errorf("leftover temporary file: %s", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk output: %v", err)
	}
}

// ---- Canonical composition --------------------------------------------------

func TestBuildPatchCanonicalSelection(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("A", 2, strp("")) // intentional empty real_en
	fx.setRealEN("B", 0, strp("real b0"))
	man, manBytes := fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "canonical")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:        fx.cfg,
		Edition:       EditionHonorifics,
		OutputDir:     out,
		BuildVersion:  "test-build",
		TargetVersion: "UNKNOWN",
	}

	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if !pre.SourcesStaged || !pre.LedgerPresent {
		t.Fatalf("preflight source state: %+v", pre)
	}
	if pre.ManifestFiles != 2 || pre.ManifestRecords != 6 || pre.ManifestRealEN != 3 {
		t.Fatalf("preflight manifest counts: %+v", pre)
	}
	if pre.OutputExists || !pre.OutputOwned || len(pre.Errors) != 0 {
		t.Fatalf("preflight output state: %+v", pre)
	}

	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.Records != 6 || res.Emitted != 6 || res.Changed != 3 || res.Unchanged != 3 || res.Empty != 1 {
		t.Fatalf("composition census: %+v", res)
	}
	if res.Files != 2 || res.ChangedBanks != 2 {
		t.Fatalf("file census: files=%d banks=%d", res.Files, res.ChangedBanks)
	}
	for _, key := range []string{
		"output_ownership", "source_ledger", "manifest_schema", "canonical_validation",
		"text_fidelity", "overlay_validation", "record_mapping", "bank_rebuild",
		"compression_roundtrip", "non_text_sections_preserved", "atomic_output",
		"post_build_verification",
	} {
		if !res.Checks[key] {
			t.Errorf("check %s not passed: %+v", key, res.Checks)
		}
	}

	m := readPatchManifest(t, out)
	if m.SchemaVersion != 1 || m.Kind != "fefw-patch" {
		t.Fatalf("manifest identity: %+v", m)
	}
	if m.Label != "TEST / INCOMPLETE" || m.ReleaseReady {
		t.Fatalf("manifest must be a clearly-marked test build: label=%q release_ready=%v", m.Label, m.ReleaseReady)
	}
	if m.Edition != EditionHonorifics || m.BuildVersion != "test-build" || m.TargetVersion != "UNKNOWN" {
		t.Fatalf("manifest build metadata: %+v", m)
	}
	if m.Source.ManifestSHA256 != shaBytes(manBytes) {
		t.Fatalf("manifest source hash mismatch")
	}
	if m.Source.TitleID != "UNKNOWN" || m.Source.GameVersion != "UNKNOWN" || m.Source.Region != "UNKNOWN" {
		t.Fatalf("unknown game identity must stay explicit: %+v", m.Source)
	}
	if m.Source.TranslationFormat != "fefw-shards-v1" {
		t.Fatalf("translation format: %s", m.Source.TranslationFormat)
	}
	if m.Composition.Banks != 2 || m.Composition.ChangedBanks != 2 || m.Composition.Records != 6 {
		t.Fatalf("manifest composition: %+v", m.Composition)
	}
	if m.TotalCompressedBytes <= 0 || m.TotalDecompressed <= 0 {
		t.Fatalf("manifest sizes: %+v", m)
	}
	if len(m.Files) != 2 {
		t.Fatalf("manifest files: %+v", m.Files)
	}
	if m.Files[0].Path != PatchModDir(EditionHonorifics)+"/romfs/Msg/USen/A.msbt.zst" || m.Files[1].Path != PatchModDir(EditionHonorifics)+"/romfs/Msg/USen/B.msbt.zst" {
		t.Fatalf("manifest paths not deterministic: %+v", m.Files)
	}
	if m.BuildID == "" {
		t.Fatal("empty build id")
	}
	// The source manifest itself must be untouched by the build.
	if _, err := os.Stat(filepath.Join(fx.cfg.TranslationsDir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if man.Counts.RealEN != 3 {
		t.Fatalf("fixture manifest real_en count: %d", man.Counts.RealEN)
	}

	texts := readPatchBankTexts(t, out, EditionHonorifics, "A")
	if got := []string{texts[0], texts[1], texts[2], texts[3]}; !equalStrings(got, []string{"real a0", "official a1", "", "official a3"}) {
		t.Fatalf("canonical A composition: %#v", got)
	}
	btexts := readPatchBankTexts(t, out, EditionHonorifics, "B")
	if got := []string{btexts[0], btexts[1]}; !equalStrings(got, []string{"real b0", "official b1"}) {
		t.Fatalf("canonical B composition: %#v", got)
	}
	assertNoPatchTempFiles(t, out)

	pre, err = PatchPreflight(opt)
	if err != nil {
		t.Fatalf("post-build preflight: %v", err)
	}
	if !pre.OutputExists || !pre.OutputOwned || pre.OutputFiles != 3 {
		t.Fatalf("post-build preflight: %+v", pre)
	}
	if !pre.ZipExists || !strings.HasPrefix(pre.ZipPath, patchDistRel+"/") {
		t.Fatalf("post-build dist archive was not discovered: %+v", pre)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- No-Honorifics edition --------------------------------------------------

func TestBuildPatchNoHonorificsOverride(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("A", 2, strp(""))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	ovPath := fx.writeOverlay([]NoHonorificsOverride{{
		RecordID:         fx.record("A", 0).RecordID,
		BaseRealENSHA256: shaHexString("real a0"),
		RealEN:           "no-honorific a0",
	}})

	out := filepath.Join(fx.root, "out", "no-honorifics")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:       fx.cfg,
		Edition:      EditionNoHonorifics,
		OutputDir:    out,
		OverlayPath:  ovPath,
		BuildVersion: "test-build",
	}
	pre, err := PatchPreflight(opt)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if !pre.OverlayPresent || pre.OverlayOverrides != 1 {
		t.Fatalf("preflight overlay: %+v", pre)
	}

	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.Overrides != 1 || res.Changed != 3 || res.Files != 2 {
		t.Fatalf("no-honorifics census: %+v", res)
	}
	texts := readPatchBankTexts(t, out, EditionNoHonorifics, "A")
	if texts[0] != "no-honorific a0" {
		t.Fatalf("override not applied: %q", texts[0])
	}
	m := readPatchManifest(t, out)
	if m.Edition != EditionNoHonorifics || m.Source.OverlayOverrides != 1 || m.Source.OverlaySHA256 == "" {
		t.Fatalf("overlay manifest metadata: %+v", m)
	}
	if m.Composition.Overrides != 1 {
		t.Fatalf("overlay composition: %+v", m.Composition)
	}
}

func TestBuildPatchRejectsInvalidOverlays(t *testing.T) {
	setup := func(t *testing.T) (*patchTestFixture, string) {
		fx := newPatchTestFixture(t)
		fx.setRealEN("A", 0, strp("real a0"))
		fx.writeTranslations()
		out := filepath.Join(fx.root, "out", "overlay")
		return fx, out
	}
	build := func(fx *patchTestFixture, out, ov string) *PatchResult {
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:      fx.cfg,
			Edition:     EditionNoHonorifics,
			OutputDir:   out,
			OverlayPath: ov,
		}, nil)
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		return res
	}

	t.Run("stale base hash", func(t *testing.T) {
		fx, out := setup(t)
		ov := fx.writeOverlay([]NoHonorificsOverride{{
			RecordID:         fx.record("A", 0).RecordID,
			BaseRealENSHA256: shaHexString("stale"),
			RealEN:           "alternative",
		}})
		res := build(fx, out, ov)
		if res.OK() || !strings.Contains(patchTestErrors(res), "stale no-honorifics base hash") {
			t.Fatalf("expected stale hash rejection, got %s", patchTestErrors(res))
		}
	})

	t.Run("unknown record", func(t *testing.T) {
		fx, out := setup(t)
		ov := fx.writeOverlay([]NoHonorificsOverride{{
			RecordID:         "fefw:missing",
			BaseRealENSHA256: shaHexString("real a0"),
			RealEN:           "alternative",
		}})
		res := build(fx, out, ov)
		if res.OK() || !strings.Contains(patchTestErrors(res), "unknown record") {
			t.Fatalf("expected unknown record rejection, got %s", patchTestErrors(res))
		}
	})

	t.Run("record without real_en", func(t *testing.T) {
		fx, out := setup(t)
		ov := fx.writeOverlay([]NoHonorificsOverride{{
			RecordID:         fx.record("A", 1).RecordID,
			BaseRealENSHA256: shaHexString("whatever"),
			RealEN:           "alternative",
		}})
		res := build(fx, out, ov)
		if res.OK() || !strings.Contains(patchTestErrors(res), "without active real_en") {
			t.Fatalf("expected missing real_en rejection, got %s", patchTestErrors(res))
		}
	})

	t.Run("redundant override", func(t *testing.T) {
		fx, out := setup(t)
		ov := fx.writeOverlay([]NoHonorificsOverride{{
			RecordID:         fx.record("A", 0).RecordID,
			BaseRealENSHA256: shaHexString("real a0"),
			RealEN:           "real a0",
		}})
		res := build(fx, out, ov)
		if res.OK() || !strings.Contains(patchTestErrors(res), "redundant") {
			t.Fatalf("expected redundant override rejection, got %s", patchTestErrors(res))
		}
	})

	t.Run("duplicate override", func(t *testing.T) {
		fx, out := setup(t)
		ov := fx.writeOverlay([]NoHonorificsOverride{
			{RecordID: fx.record("A", 0).RecordID, BaseRealENSHA256: shaHexString("real a0"), RealEN: "one"},
			{RecordID: fx.record("A", 0).RecordID, BaseRealENSHA256: shaHexString("real a0"), RealEN: "two"},
		})
		res := build(fx, out, ov)
		if res.OK() || !strings.Contains(patchTestErrors(res), "duplicate no-honorifics override") {
			t.Fatalf("expected duplicate override rejection, got %s", patchTestErrors(res))
		}
	})

	t.Run("bad header", func(t *testing.T) {
		fx, out := setup(t)
		p := filepath.Join(fx.cfg.TranslationsDir, "variants", "no-honorifics.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"schema_version":2,"variant":"other","base":"canonical","overrides":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		res := build(fx, out, p)
		if res.OK() || !strings.Contains(patchTestErrors(res), "invalid no-honorifics overlay header") {
			t.Fatalf("expected overlay header rejection, got %s", patchTestErrors(res))
		}
	})
}

// ---- Control-token safety ---------------------------------------------------

func setA3ControlOfficial(fx *patchTestFixture) {
	// Replace A3's official text with a raw trailing control byte. The
	// canonical token form is "official a3<#CTRL:0E>".
	bank := fx.banks[0]
	bank.EN[3] = "official a3\x0e"
	fx.banks[0] = bank
	// Rebuild the source tree and corpus so records match the new bytes.
	fx.writeSource()
	corp, err := LoadCorpus(fx.cfg)
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.corp = corp
	ids := NewIDRegistry()
	var records []Record
	for i := range fx.banks {
		b := findBank(corp, fx.banks[i].Name)
		recs, _, _, _, err := BuildBankRecords(*b, nil, ids)
		if err != nil {
			fx.t.Fatal(err)
		}
		for j := range recs {
			finalizePatchTestRecord(&recs[j])
		}
		records = append(records, recs...)
	}
	fx.records = records
	fx.writeLedger()
}

func TestBuildPatchControlTokenRejection(t *testing.T) {
	fx := newPatchTestFixture(t)
	setA3ControlOfficial(fx)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("A", 2, strp(""))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.setRealEN("A", 3, strp("real a3<#CTRL:0E><#CTRL:0E>")) // one control too many
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "control-fallback")
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:       fx.cfg,
		Edition:      EditionHonorifics,
		OutputDir:    out,
		BuildVersion: "test-build",
	}, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	if res.Rejections != 1 {
		t.Fatalf("expected one rejected unsafe real_en: %+v", res)
	}
	if res.Fallbacks != 0 {
		t.Fatalf("a non-null real_en must not be reported as an official_en fallback: %+v", res)
	}
	if len(res.Warnings) == 0 || !strings.Contains(strings.Join(res.Warnings, " "), "blocked release-ready") {
		t.Fatalf("rejection warning missing: %+v", res.Warnings)
	}
	texts := readPatchBankTexts(t, out, EditionHonorifics, "A")
	if texts[3] != "official a3\x0e" {
		t.Fatalf("rejection did not retain the original official slot: %q", texts[3])
	}
	m := readPatchManifest(t, out)
	if m.Composition.Rejections != 1 || m.Composition.Fallbacks != 0 {
		t.Fatalf("manifest rejection census: %+v", m.Composition)
	}
	if !m.ReleaseBlocked || len(m.ReleaseBlockers) != 1 {
		t.Fatalf("manifest must be explicitly release-blocked: blocked=%v blockers=%v", m.ReleaseBlocked, m.ReleaseBlockers)
	}
	if m.ReleaseReady {
		t.Fatalf("a rejected real_en must never be release ready")
	}
}

func TestBuildPatchAcceptsMatchingControlTokens(t *testing.T) {
	fx := newPatchTestFixture(t)
	setA3ControlOfficial(fx)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("A", 2, strp(""))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.setRealEN("A", 3, strp("real a3<#CTRL:0E>")) // same control sequence
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "control-match")
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:    fx.cfg,
		Edition:   EditionHonorifics,
		OutputDir: out,
	}, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res.OK() || res.Fallbacks != 0 || res.Changed != 4 {
		t.Fatalf("matching control tokens rejected: %+v %s", res, patchTestErrors(res))
	}
	texts := readPatchBankTexts(t, out, EditionHonorifics, "A")
	if texts[3] != "real a3\x0e" {
		t.Fatalf("matching control replacement not applied: %q", texts[3])
	}
}

// ---- Determinism and incremental builds -------------------------------------

func TestBuildPatchIsDeterministicAndReusesFiles(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("A", 2, strp(""))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()

	opt1 := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: filepath.Join(fx.root, "out", "one")}
	opt2 := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: filepath.Join(fx.root, "out", "two")}
	r1, err := BuildPatch(context.Background(), opt1, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	r2, err := BuildPatch(context.Background(), opt2, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("second build: %v %s", err, patchTestErrors(r2))
	}
	if r1.ManifestSHA != r2.ManifestSHA {
		t.Fatalf("manifest hashes differ: %s vs %s", r1.ManifestSHA, r2.ManifestSHA)
	}
	if r1.ZipSHA == "" || r1.ZipSHA != r2.ZipSHA {
		t.Fatalf("archive hashes differ: %s vs %s", r1.ZipSHA, r2.ZipSHA)
	}
	for _, rel := range []string{
		"BUILD_MANIFEST.json",
		PatchModDir(EditionHonorifics) + "/romfs/Msg/USen/A.msbt.zst",
		PatchModDir(EditionHonorifics) + "/romfs/Msg/USen/B.msbt.zst",
	} {
		a, err := os.ReadFile(filepath.Join(opt1.OutputDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(opt2.OutputDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("%s differs between deterministic builds", rel)
		}
	}
	a, err := os.ReadFile(filepath.Join(fx.root, filepath.FromSlash(patchDistRel), r1.ZipName))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(fx.root, filepath.FromSlash(patchDistRel), r2.ZipName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("dist archive differs between deterministic builds")
	}

	r3, err := BuildPatch(context.Background(), opt1, nil)
	if err != nil || !r3.OK() {
		t.Fatalf("rebuild: %v %s", err, patchTestErrors(r3))
	}
	if r3.ReusedFiles != r1.Files {
		t.Fatalf("expected %d reused files, got %d", r1.Files, r3.ReusedFiles)
	}
	if r3.StaleRemoved != 0 {
		t.Fatalf("unexpected stale removals: %d", r3.StaleRemoved)
	}
	if r3.ManifestSHA != r1.ManifestSHA {
		t.Fatalf("rebuild changed manifest hash")
	}
}

func TestBuildPatchRemovesStaleOwnedFiles(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("A", 2, strp(""))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "incremental")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() || r1.Files != 2 {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	if _, err := os.Stat(filepath.Join(out, PatchModDir(EditionHonorifics), "romfs", "Msg", "USen", "B.msbt.zst")); err != nil {
		t.Fatalf("B overlay missing after first build: %v", err)
	}

	// B no longer has any effective change.
	fx.setRealEN("B", 0, nil)
	fx.writeTranslations()
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("second build: %v %s", err, patchTestErrors(r2))
	}
	if r2.Files != 1 || r2.StaleRemoved != 1 || r2.ReusedFiles != 1 {
		t.Fatalf("incremental census: files=%d stale=%d reused=%d", r2.Files, r2.StaleRemoved, r2.ReusedFiles)
	}
	if _, err := os.Stat(filepath.Join(out, PatchModDir(EditionHonorifics), "romfs", "Msg", "USen", "B.msbt.zst")); !os.IsNotExist(err) {
		t.Fatalf("stale B overlay was not removed: %v", err)
	}
	m := readPatchManifest(t, out)
	if len(m.Files) != 1 || m.Files[0].Bank != "A" {
		t.Fatalf("stale manifest entry: %+v", m.Files)
	}
}

// ---- Preflight, cancellation and source authentication ----------------------

func TestBuildPatchNoEffectiveChanges(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "no-change")
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:    fx.cfg,
		Edition:   EditionHonorifics,
		OutputDir: out,
	}, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res.OK() {
		t.Fatalf("no-change build failed: %s", patchTestErrors(res))
	}
	if res.Files != 0 || res.Changed != 0 || res.Unchanged != 6 {
		t.Fatalf("no-change census: %+v", res)
	}
	if !strings.Contains(strings.Join(res.Warnings, " "), "no effective text changes") {
		t.Fatalf("missing no-change warning: %+v", res.Warnings)
	}
	m := readPatchManifest(t, out)
	if len(m.Files) != 0 {
		t.Fatalf("no-change manifest lists files: %+v", m.Files)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "BUILD_MANIFEST.json" {
		t.Fatalf("no-change output must contain only the manifest: %v", entries)
	}
}

func TestBuildPatchCanceledDoesNotWrite(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "canceled")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := BuildPatch(ctx, PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v (result %+v)", err, res)
	}
	if res != nil {
		t.Fatalf("canceled build returned a result: %+v", res)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("canceled build created output: %v", statErr)
	}
}

func TestBuildPatchRejectsUnverifiedSource(t *testing.T) {
	t.Run("changed source file", func(t *testing.T) {
		fx := newPatchTestFixture(t)
		fx.writeTranslations()
		p := filepath.Join(fx.cfg.SourceRoot, "romfs", "Msg", "USen", "A.msbt.zst")
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte{0}); err != nil {
			t.Fatal(err)
		}
		f.Close()
		out := filepath.Join(fx.root, "out", "changed-source")
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.OK() || !strings.Contains(patchTestErrors(res), "source hash changed") {
			t.Fatalf("expected source hash rejection, got %s", patchTestErrors(res))
		}
		if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
			t.Fatalf("failed build created output: %v", statErr)
		}
	})

	t.Run("missing ledger", func(t *testing.T) {
		fx := newPatchTestFixture(t)
		fx.writeTranslations()
		if err := os.Remove(filepath.Join(fx.cfg.EvidenceDir, "SOURCE_HASH_LEDGER.json")); err != nil {
			t.Fatal(err)
		}
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:    fx.cfg,
			Edition:   EditionHonorifics,
			OutputDir: filepath.Join(fx.root, "out", "no-ledger"),
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.OK() || !strings.Contains(patchTestErrors(res), "source ledger") {
			t.Fatalf("expected ledger rejection, got %s", patchTestErrors(res))
		}
	})

	t.Run("missing source tree", func(t *testing.T) {
		fx := newPatchTestFixture(t)
		fx.writeTranslations()
		if err := os.RemoveAll(fx.cfg.SourceRoot); err != nil {
			t.Fatal(err)
		}
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:    fx.cfg,
			Edition:   EditionHonorifics,
			OutputDir: filepath.Join(fx.root, "out", "no-source"),
		}, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.OK() || !strings.Contains(patchTestErrors(res), "source inventory") {
			t.Fatalf("expected source inventory rejection, got %s", patchTestErrors(res))
		}
	})
}

// ---- Output ownership and location safety -----------------------------------

func TestBuildPatchRefusesUnrelatedOutput(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "unrelated")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(out, "notes.txt")
	if err := os.WriteFile(notes, []byte("owner data\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.OK() || !strings.Contains(patchTestErrors(res), "not empty") {
		t.Fatalf("expected unrelated output rejection, got %s", patchTestErrors(res))
	}
	if b, err := os.ReadFile(notes); err != nil || string(b) != "owner data\n" {
		t.Fatalf("unrelated file was touched: %v %q", err, b)
	}
}

func TestBuildPatchRefusesSymlinkOutput(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	realDir := filepath.Join(fx.root, "out", "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(fx.root, "out", "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: link}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.OK() || !strings.Contains(patchTestErrors(res), "symlink") {
		t.Fatalf("expected symlink rejection, got %s", patchTestErrors(res))
	}
}

func TestBuildPatchRefusesUnownedFileInPreviousBuild(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "owned")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out}
	if res, err := BuildPatch(context.Background(), opt, nil); err != nil || !res.OK() {
		t.Fatalf("initial build: %v %s", err, patchTestErrors(res))
	}
	extra := filepath.Join(out, PatchModDir(EditionHonorifics), "romfs", "Msg", "USen", "extra.txt")
	if err := os.WriteFile(extra, []byte("unowned"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.OK() || !strings.Contains(patchTestErrors(res), "not owned") {
		t.Fatalf("expected unowned-file rejection, got %s", patchTestErrors(res))
	}
	if b, err := os.ReadFile(extra); err != nil || string(b) != "unowned" {
		t.Fatalf("unowned file was touched: %v %q", err, b)
	}
}

func TestBuildPatchRejectsUnsafeOutputLocations(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.writeTranslations()
	cases := []struct {
		name string
		out  string
		want string
	}{
		{"inside translations", filepath.Join(fx.cfg.TranslationsDir, "out"), "inside translations"},
		{"project root", fx.root, "must not be the project root"},
		{"contains project root", filepath.Dir(fx.root), "must not contain the project root"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: tc.out}, nil)
			if err == nil {
				t.Fatalf("expected a configuration error, got result %+v", res)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

// ---- Physical mapping validation --------------------------------------------

func TestValidatePatchRecordRejectsMismatchedIdentity(t *testing.T) {
	fx := newPatchTestFixture(t)
	bank := findBank(fx.corp, "A")
	if bank == nil {
		t.Fatal("fixture bank A missing")
	}
	if err := validatePatchRecord(*fx.record("A", 0), bank); err != nil {
		t.Fatalf("baseline record rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Record)
		want   string
	}{
		{"label", func(r *Record) { r.Source.Label = "WRONG" }, "does not match authenticated label"},
		{"asset", func(r *Record) { r.Source.OfficialENAsset = strp("Msg/USen/Z.msbt.zst") }, "does not match authenticated asset"},
		{"hash", func(r *Record) { r.Source.OfficialENSourceSHA256 = strp("deadbeef") }, "does not match authenticated"},
		{"index", func(r *Record) { r.Source.EntryIndex = 999 }, "out of range"},
		{"text fidelity", func(r *Record) { r.Text.OfficialEN = strp("different text") }, "text fidelity mismatch"},
		{"missing bank", func(r *Record) { r.Source.Bank = "" }, "source.bank is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := *fx.record("A", 0)
			tc.mutate(&rec)
			err := validatePatchRecord(rec, bank)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestComposePatchPlanRejectsDuplicateAndUnknownSlots(t *testing.T) {
	fx := newPatchTestFixture(t)
	bank := findBank(fx.corp, "A")
	if bank == nil {
		t.Fatal("fixture bank A missing")
	}
	norm := &normalizedPatchOptions{PatchOptions: PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Edition: EditionHonorifics}}
	newPlan := func(records []Record, byBank map[string][]Record) *patchPlan {
		return &patchPlan{
			normalized:  norm,
			bankByName:  map[string]*Bank{"A": bank},
			records:     records,
			byBank:      byBank,
			replace:     map[string]map[int][]byte{},
			changedFile: map[string]int{},
		}
	}

	t.Run("duplicate slot", func(t *testing.T) {
		rec := *fx.record("A", 0)
		records := []Record{rec, rec}
		plan := newPlan(records, map[string][]Record{"A": records})
		if _, err := composePatchPlan(plan, nil); err == nil || !strings.Contains(err.Error(), "claimed by both") {
			t.Fatalf("expected duplicate slot rejection, got %v", err)
		}
	})

	t.Run("unknown bank", func(t *testing.T) {
		rec := *fx.record("A", 0)
		rec.Source.Bank = "MISSING"
		records := []Record{rec}
		plan := newPlan(records, map[string][]Record{"MISSING": records})
		if _, err := composePatchPlan(plan, nil); err == nil || !strings.Contains(err.Error(), "unknown bank") {
			t.Fatalf("expected unknown bank rejection, got %v", err)
		}
	})
}

func TestLoadPatchRecordsRejectsUnsafeManifestPaths(t *testing.T) {
	man := &Manifest{
		SchemaVersion: 1,
		Files:         []ManifestFile{{Path: "../escape.json", SHA256: "x", Records: 0, Type: "unclassified"}},
	}
	if _, _, err := loadPatchRecords(Config{TranslationsDir: t.TempDir()}, man); err == nil || !strings.Contains(err.Error(), "unsafe manifest path") {
		t.Fatalf("expected unsafe path rejection, got %v", err)
	}

	dup := &Manifest{
		SchemaVersion: 1,
		Files: []ManifestFile{
			{Path: "unclassified/A.json", SHA256: "x", Records: 0, Type: "unclassified"},
			{Path: "unclassified/A.json", SHA256: "y", Records: 0, Type: "unclassified"},
		},
	}
	if _, _, err := loadPatchRecords(Config{TranslationsDir: t.TempDir()}, dup); err == nil || !strings.Contains(err.Error(), "duplicate manifest path") {
		t.Fatalf("expected duplicate path rejection, got %v", err)
	}
}

// ---- LayeredFS layout, archive packaging and independence -------------------

func readPatchArchive(t *testing.T, root string, pkg *PatchPackage) (map[string][]byte, *zip.Reader) {
	t.Helper()
	if pkg == nil {
		t.Fatal("manifest has no package")
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(pkg.Path)))
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	if int64(len(raw)) != pkg.Size || shaBytes(raw) != pkg.SHA256 {
		t.Fatalf("archive metadata mismatch: size=%d/%d sha=%s/%s", len(raw), pkg.Size, shaBytes(raw), pkg.SHA256)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open archive: %v", err)
	}
	entries := map[string][]byte{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.FileInfo().Mode()&os.ModeSymlink != 0 {
			t.Fatalf("archive has a non-regular entry %q", f.Name)
		}
		if _, dup := entries[f.Name]; dup {
			t.Fatalf("duplicate archive entry %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[f.Name] = body
	}
	return entries, zr
}

func TestBuildPatchLayeredFSLayoutAndUnknownTitleID(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "layout")
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:       fx.cfg,
		Edition:      EditionHonorifics,
		OutputDir:    out,
		BuildVersion: "test-build",
	}, nil)
	if err != nil || !res.OK() {
		t.Fatalf("build: %v %s", err, patchTestErrors(res))
	}
	modRoot := PatchModDir(EditionHonorifics)
	if res.Layout != PatchLayoutLayeredFS || res.ModRoot != modRoot {
		t.Fatalf("layout result: %+v", res)
	}
	wantZipName, err := PatchArchiveName(EditionHonorifics, "test-build", patchTestModVersion, "UNKNOWN")
	if err != nil {
		t.Fatalf("archive name: %v", err)
	}
	if res.ZipName != wantZipName || res.ZipPath != patchDistRel+"/"+wantZipName {
		t.Fatalf("archive naming: %q %q", res.ZipName, res.ZipPath)
	}
	if _, err := os.Stat(filepath.Join(fx.root, filepath.FromSlash(patchDistRel), wantZipName)); err != nil {
		t.Fatalf("final archive is not directly in %s: %v", patchDistRel, err)
	}
	if _, err := os.Stat(filepath.Join(out, "dist")); !os.IsNotExist(err) {
		t.Fatalf("per-edition output still contains a dist delivery tree: %v", err)
	}
	if !res.Validation.AssetsGenerated || !res.Validation.BinariesValidated || !res.Validation.PackageAssembled {
		t.Fatalf("delivery validation levels: %+v", res.Validation)
	}
	if res.Validation.LoaderConfirmed != "UNKNOWN_NOT_TESTED" || res.Validation.InGameConfirmed != "UNKNOWN_NOT_TESTED" || res.Validation.Runtime != "UNKNOWN_NOT_TESTED" {
		t.Fatalf("runtime must stay unclaimed: %+v", res.Validation)
	}
	if _, err := os.Stat(filepath.Join(out, modRoot, "romfs", "Msg", "USen", "A.msbt.zst")); err != nil {
		t.Fatalf("mod tree path missing: %v", err)
	}
	m := readPatchManifest(t, out)
	if m.Layout != PatchLayoutLayeredFS || m.ModRoot != modRoot || m.TargetVersion != "UNKNOWN" {
		t.Fatalf("manifest layout metadata: %+v", m)
	}
	if m.Source.TitleID != "UNKNOWN" || m.Source.Region != "UNKNOWN" || m.Source.GameVersion != "UNKNOWN" {
		t.Fatalf("unknown title identity was invented: %+v", m.Source)
	}
	if m.Package == nil || m.Package.Path != patchDistRel+"/"+wantZipName || m.Package.Root != modRoot {
		t.Fatalf("manifest package: %+v", m.Package)
	}
	if _, err := os.Stat(filepath.Join(out, "atmosphere")); !os.IsNotExist(err) {
		t.Fatalf("unknown title id must not create an atmosphere directory: %v", err)
	}

	if _, err := PatchModRoot(EditionHonorifics, PatchLayoutAtmosphere, "UNKNOWN"); err == nil {
		t.Fatal("unknown title id must be rejected for the atmosphere layout")
	}
	if _, err := PatchModRoot(EditionHonorifics, PatchLayoutAtmosphere, "not-hex"); err == nil {
		t.Fatal("malformed title id must be rejected")
	}
	root, err := PatchModRoot(EditionHonorifics, PatchLayoutAtmosphere, "0100ABCDEF123456")
	if err != nil || root != "atmosphere/contents/0100abcdef123456" {
		t.Fatalf("known title id layout: %q %v", root, err)
	}

	atmOut := filepath.Join(fx.root, "out", "atmosphere-unknown")
	res, err = BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:    fx.cfg,
		Edition:   EditionHonorifics,
		OutputDir: atmOut,
		Layout:    PatchLayoutAtmosphere,
	}, nil)
	if err != nil {
		t.Fatalf("atmosphere build returned a setup error: %v", err)
	}
	if res.OK() || !strings.Contains(patchTestErrors(res), "title id") {
		t.Fatalf("atmosphere layout with unknown title id must fail explicitly: %s", patchTestErrors(res))
	}
	if _, err := os.Stat(atmOut); !os.IsNotExist(err) {
		t.Fatalf("failed atmosphere layout wrote output: %v", err)
	}
}

func TestBuildPatchArchiveMatchesPublishedTree(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "archive")
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:       fx.cfg,
		Edition:      EditionHonorifics,
		OutputDir:    out,
		BuildVersion: "test-build",
	}, nil)
	if err != nil || !res.OK() {
		t.Fatalf("build: %v %s", err, patchTestErrors(res))
	}
	m := readPatchManifest(t, out)
	entries, _ := readPatchArchive(t, fx.root, m.Package)
	if len(entries) != len(m.Files) {
		t.Fatalf("archive entries=%d files=%d", len(entries), len(m.Files))
	}
	for _, f := range m.Files {
		got, ok := entries[f.Path]
		if !ok {
			t.Fatalf("archive missing %s", f.Path)
		}
		onDisk, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(f.Path)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, onDisk) {
			t.Fatalf("archive %s differs from the published tree", f.Path)
		}
		if !strings.HasPrefix(f.Path, m.ModRoot+"/romfs/Msg/USen/") {
			t.Fatalf("archive entry is outside the mod root: %s", f.Path)
		}
	}
	if _, ok := entries["BUILD_MANIFEST.json"]; ok {
		t.Fatal("manifest must not be inside the ready-to-extract archive")
	}
}

func TestBuildPatchEditionsAreIndependent(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	ovPath := fx.writeOverlay([]NoHonorificsOverride{{
		RecordID:         fx.record("A", 0).RecordID,
		BaseRealENSHA256: shaHexString("real a0"),
		RealEN:           "no-honorific a0",
	}})

	honOut := filepath.Join(fx.root, "out", "honorifics")
	noHonOut := filepath.Join(fx.root, "out", "no-honorifics")
	hon, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionHonorifics, OutputDir: honOut, BuildVersion: "test-build",
	}, nil)
	if err != nil || !hon.OK() {
		t.Fatalf("canonical build: %v %s", err, patchTestErrors(hon))
	}
	noHon, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionNoHonorifics, OutputDir: noHonOut, OverlayPath: ovPath, BuildVersion: "test-build",
	}, nil)
	if err != nil || !noHon.OK() {
		t.Fatalf("no-honorifics build: %v %s", err, patchTestErrors(noHon))
	}

	honMan, noHonMan := readPatchManifest(t, honOut), readPatchManifest(t, noHonOut)
	if honMan.ModRoot != PatchModDir(EditionHonorifics) || noHonMan.ModRoot != PatchModDir(EditionNoHonorifics) {
		t.Fatalf("edition mod roots: %q %q", honMan.ModRoot, noHonMan.ModRoot)
	}
	if honMan.Edition != EditionHonorifics || noHonMan.Edition != EditionNoHonorifics {
		t.Fatalf("edition metadata: %q %q", honMan.Edition, noHonMan.Edition)
	}
	wantHonName, err := PatchArchiveName(EditionHonorifics, "test-build", patchTestModVersion, "UNKNOWN")
	if err != nil {
		t.Fatalf("archive name: %v", err)
	}
	wantNoHonName, err := PatchArchiveName(EditionNoHonorifics, "test-build", patchTestModVersion, "UNKNOWN")
	if err != nil {
		t.Fatalf("archive name: %v", err)
	}
	if honMan.Package.Name != wantHonName || noHonMan.Package.Name != wantNoHonName {
		t.Fatalf("edition archive names: %q %q", honMan.Package.Name, noHonMan.Package.Name)
	}
	for _, pkg := range []*PatchPackage{honMan.Package, noHonMan.Package} {
		if !strings.HasPrefix(pkg.Path, patchDistRel+"/") {
			t.Fatalf("edition archive is not directly in %s: %+v", patchDistRel, pkg)
		}
		if _, err := os.Stat(filepath.Join(fx.root, filepath.FromSlash(pkg.Path))); err != nil {
			t.Fatalf("edition archive missing from %s: %v", patchDistRel, err)
		}
	}
	honEntries, _ := readPatchArchive(t, fx.root, honMan.Package)
	noHonEntries, _ := readPatchArchive(t, fx.root, noHonMan.Package)
	for name := range honEntries {
		if !strings.HasPrefix(name, honMan.ModRoot+"/") {
			t.Fatalf("canonical archive contains foreign path %s", name)
		}
	}
	for name := range noHonEntries {
		if !strings.HasPrefix(name, noHonMan.ModRoot+"/") {
			t.Fatalf("no-honorifics archive contains foreign path %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(honOut, noHonMan.ModRoot)); !os.IsNotExist(err) {
		t.Fatalf("canonical output contains the no-honorifics tree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(noHonOut, honMan.ModRoot)); !os.IsNotExist(err) {
		t.Fatalf("no-honorifics output contains the canonical tree: %v", err)
	}
	if got := readPatchBankTexts(t, noHonOut, EditionNoHonorifics, "A"); got[0] != "no-honorific a0" {
		t.Fatalf("override was not confined to its edition: %q", got[0])
	}
	if got := readPatchBankTexts(t, honOut, EditionHonorifics, "A"); got[0] != "real a0" {
		t.Fatalf("canonical edition was contaminated: %q", got[0])
	}
}

func TestBuildPatchArchivesLandDirectlyInDistForBothEditions(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	overlay := fx.writeOverlay(nil)

	for _, edition := range []EnglishEdition{EditionHonorifics, EditionNoHonorifics} {
		out := filepath.Join(fx.root, "out", "dist-"+string(edition))
		opt := PatchOptions{
			SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:        fx.cfg,
			Edition:       edition,
			OutputDir:     out,
			OverlayPath:   overlay,
			BuildVersion:  "dist-test",
			TargetVersion: "UNKNOWN",
		}
		res, err := BuildPatch(context.Background(), opt, nil)
		if err != nil || !res.OK() {
			t.Fatalf("%s build: %v %s", edition, err, patchTestErrors(res))
		}
		want, nameErr := PatchArchiveName(edition, "dist-test", patchTestModVersion, "UNKNOWN")
		if nameErr != nil {
			t.Fatalf("%s archive name: %v", edition, nameErr)
		}
		if !strings.Contains(want, PatchModDir(edition)) {
			t.Fatalf("%s archive name does not identify the edition: %q", edition, want)
		}
		if !strings.Contains(want, "game-UNKNOWN") {
			t.Fatalf("%s archive name does not identify the game version: %q", edition, want)
		}
		if res.ZipName != want || res.ZipPath != patchDistRel+"/"+want {
			t.Fatalf("%s archive path: %q %q", edition, res.ZipName, res.ZipPath)
		}
		full := filepath.Join(fx.root, filepath.FromSlash(patchDistRel), want)
		if _, err := os.Stat(full); err != nil {
			t.Fatalf("%s final archive not directly in %s: %v", edition, patchDistRel, err)
		}
		if _, err := os.Stat(filepath.Join(out, "dist")); !os.IsNotExist(err) {
			t.Fatalf("%s output still contains a dist delivery subtree: %v", edition, err)
		}
		if res.DistDir != patchDistRel {
			t.Fatalf("%s dist dir: %q", edition, res.DistDir)
		}
	}
}

// stubVoiceExeFSPatch returns the verified deterministic voice patch metadata
// without reading the private executable. It exercises the default undub
// packaging path; the real BuildVoiceExeFSPatch authenticates the image.
func stubVoiceExeFSPatch(modRoot string) (*ExeFSVoicePatch, []byte) {
	data := buildVoiceExeFSIPS(voiceExeFSReplacements)
	install := voiceExeFSInstallPath(modRoot, voiceExeFSBuildID)
	return &ExeFSVoicePatch{
		Module:       voiceExeFSModule,
		BuildID:      voiceExeFSBuildID,
		SourceSHA:    voiceExeFSSourceSHA256,
		SourceSize:   voiceExeFSSourceSize,
		Format:       voiceExeFSPatchFormat,
		PatchSet:     voiceExeFSPatchSet,
		Path:         install,
		InstallPath:  install,
		InstallPaths: []string{install},
		SHA256:       shaBytes(data),
		Size:         int64(len(data)),
	}, data
}

func TestBuildPatchIncludesUndubByDefaultAndNoUndubExcludesIt(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	overlay := fx.writeOverlay(nil)

	original := buildVoiceExeFSPatchForBuild
	buildVoiceExeFSPatchForBuild = func(_ Config, modRoot string) (*ExeFSVoicePatch, []byte, error) {
		patch, data := stubVoiceExeFSPatch(modRoot)
		return patch, data, nil
	}
	defer func() { buildVoiceExeFSPatchForBuild = original }()

	for _, edition := range []EnglishEdition{EditionHonorifics, EditionNoHonorifics} {
		out := filepath.Join(fx.root, "out", "undub-default-"+string(edition))
		res, err := BuildPatch(context.Background(), PatchOptions{
			SkipVoiceRomFSPatch: true,
			Config:              fx.cfg,
			Edition:             edition,
			OutputDir:           out,
			OverlayPath:         overlay,
			BuildVersion:        "undub-default",
			TargetVersion:       "UNKNOWN",
		}, nil)
		if err != nil || !res.OK() {
			t.Fatalf("%s default undub build: %v %s", edition, err, patchTestErrors(res))
		}
		if res.ExeFSPath == "" || res.ExeFSBuildID != voiceExeFSBuildID {
			t.Fatalf("%s undub patch missing by default: %+v", edition, res)
		}
		if res.ExeFSArchivePath != patchDistRel+"/"+res.ExeFSArchiveName {
			t.Fatalf("%s exefs archive is not in %s: %q", edition, patchDistRel, res.ExeFSArchivePath)
		}
		man := readPatchManifest(t, out)
		entries, _ := readPatchArchive(t, fx.root, man.Package)
		install := voiceExeFSInstallPath(man.ModRoot, voiceExeFSBuildID)
		if _, ok := entries[install]; !ok {
			t.Fatalf("%s edition archive does not contain the mod-folder exefs patch %q", edition, install)
		}
		if len(entries) != len(man.Files) {
			t.Fatalf("%s archive entries=%d manifest files=%d", edition, len(entries), len(man.Files))
		}
		if _, err := os.Stat(filepath.Join(fx.root, filepath.FromSlash(res.ExeFSArchivePath))); err != nil {
			t.Fatalf("%s exefs archive missing from %s: %v", edition, patchDistRel, err)
		}

		staleName, nameErr := PatchExeFSArchiveName(edition, "undub-default", patchTestModVersion, "UNKNOWN")
		if nameErr != nil {
			t.Fatalf("%s exefs archive name: %v", edition, nameErr)
		}
		staleExeFS := filepath.Join(fx.root, filepath.FromSlash(patchDistRel), staleName)
		if _, err := os.Stat(staleExeFS); err != nil {
			t.Fatalf("%s default exefs archive missing before opt-out build: %v", edition, err)
		}
		outNo := filepath.Join(fx.root, "out", "undub-off-"+string(edition))
		resNo, err := BuildPatch(context.Background(), PatchOptions{
			NoUndub:       true,
			Config:        fx.cfg,
			Edition:       edition,
			OutputDir:     outNo,
			OverlayPath:   overlay,
			BuildVersion:  "undub-default",
			TargetVersion: "UNKNOWN",
		}, nil)
		if err != nil || !resNo.OK() {
			t.Fatalf("%s no-undub build: %v %s", edition, err, patchTestErrors(resNo))
		}
		if resNo.ExeFSPath != "" || resNo.ExeFSArchivePath != "" || resNo.RomFSVoicePath != "" {
			t.Fatalf("%s no-undub build still contains voice delivery: %+v", edition, resNo)
		}
		if _, err := os.Stat(staleExeFS); !os.IsNotExist(err) {
			t.Fatalf("%s no-undub build left the previous exefs archive in %s: %v", edition, patchDistRel, err)
		}
		manNo := readPatchManifest(t, outNo)
		for _, f := range manNo.Files {
			if strings.Contains(f.Path, "/exefs/") || f.Path == manNo.ModRoot+"/"+voiceTableTarget {
				t.Fatalf("%s no-undub archive still lists %q", edition, f.Path)
			}
		}
	}
}

func TestPatchArchiveValidationRejectsStaleOrDetachedEntries(t *testing.T) {
	modRoot := PatchModDir(EditionHonorifics)
	// A detached loader path must be rejected even when the manifest lists it.
	detached := "atmosphere/contents/0100abcdef123456/exefs/main.ips"
	data, err := buildFileSetArchive(map[string][]byte{detached: []byte("ips")})
	if err != nil {
		t.Fatal(err)
	}
	man := &PatchManifest{ModRoot: modRoot, Files: []PatchFile{{
		Path: detached, Format: "raw", CompressedSize: 3, CompressedSHA256: shaBytes([]byte("ips")),
	}}}
	if err := verifyArchiveMatchesManifest(data, man); err == nil {
		t.Fatal("detached atmosphere entry was accepted")
	}

	// A stale hash or size must fail even when the path and count match.
	path := modRoot + "/romfs/Msg/USen/A.msbt.zst"
	body := []byte("stale")
	data, err = buildFileSetArchive(map[string][]byte{path: body})
	if err != nil {
		t.Fatal(err)
	}
	man = &PatchManifest{ModRoot: modRoot, Files: []PatchFile{{
		Path: path, Format: "msbt.zst", CompressedSize: int64(len(body)), CompressedSHA256: shaBytes([]byte("different")),
	}}}
	if err := verifyArchiveMatchesManifest(data, man); err == nil {
		t.Fatal("stale compressed hash was accepted")
	}
	man.Files[0].CompressedSHA256 = shaBytes(body)
	man.Files[0].CompressedSize = int64(len(body)) + 1
	if err := verifyArchiveMatchesManifest(data, man); err == nil {
		t.Fatal("stale compressed size was accepted")
	}
}

func TestBuildPatchIncrementalCacheAndMinorUpdate(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()

	out := filepath.Join(fx.root, "out", "incremental-cache")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out, BuildVersion: "test-build"}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	if r1.CacheMisses != 2 || r1.CacheHits != 0 {
		t.Fatalf("first cache census: hits=%d misses=%d", r1.CacheHits, r1.CacheMisses)
	}
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("repeat build: %v %s", err, patchTestErrors(r2))
	}
	if r2.CacheHits != 2 || r2.CacheMisses != 0 {
		t.Fatalf("repeat cache census: hits=%d misses=%d", r2.CacheHits, r2.CacheMisses)
	}
	if r2.ReusedFiles != 2 || !r2.ZipReused {
		t.Fatalf("repeat reuse census: files=%d zip=%v", r2.ReusedFiles, r2.ZipReused)
	}

	// A minor canonical edit touches only the bank that owns the record.
	fx.setRealEN("A", 0, strp("real a0 v2"))
	fx.writeTranslations()
	r3, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r3.OK() {
		t.Fatalf("minor update build: %v %s", err, patchTestErrors(r3))
	}
	if r3.CacheHits != 1 || r3.CacheMisses != 1 {
		t.Fatalf("minor update cache census: hits=%d misses=%d", r3.CacheHits, r3.CacheMisses)
	}
	if r3.ReusedFiles != 1 {
		t.Fatalf("unrelated bank was rewritten: reused=%d", r3.ReusedFiles)
	}
	if r3.ManifestSHA == r2.ManifestSHA {
		t.Fatal("minor update did not change the manifest")
	}
	if got := readPatchBankTexts(t, out, EditionHonorifics, "A"); got[0] != "real a0 v2" {
		t.Fatalf("minor update not applied: %q", got[0])
	}
}

func TestBuildPatchCacheInvalidatesOnOverlayChange(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	ov := fx.writeOverlay([]NoHonorificsOverride{{
		RecordID:         fx.record("A", 0).RecordID,
		BaseRealENSHA256: shaHexString("real a0"),
		RealEN:           "no-honorific a0",
	}})
	out := filepath.Join(fx.root, "out", "overlay-cache")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionNoHonorifics, OutputDir: out, OverlayPath: ov, BuildVersion: "test-build"}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	if r1.CacheMisses != 1 {
		t.Fatalf("first cache census: %+v", r1)
	}
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() || r2.CacheHits != 1 {
		t.Fatalf("repeat cache census: %v %+v", err, r2)
	}
	ov2 := fx.writeOverlay([]NoHonorificsOverride{{
		RecordID:         fx.record("A", 0).RecordID,
		BaseRealENSHA256: shaHexString("real a0"),
		RealEN:           "no-honorific a0 revised",
	}})
	opt.OverlayPath = ov2
	r3, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r3.OK() {
		t.Fatalf("overlay update build: %v %s", err, patchTestErrors(r3))
	}
	if r3.CacheHits != 0 || r3.CacheMisses != 1 {
		t.Fatalf("overlay change did not invalidate the cache: %+v", r3)
	}
	if got := readPatchBankTexts(t, out, EditionNoHonorifics, "A"); got[0] != "no-honorific a0 revised" {
		t.Fatalf("overlay update not applied: %q", got[0])
	}
}

func TestBuildPatchRejectsCorruptCacheAndUnsafeArchivePaths(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "cache-corrupt")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	cacheDir := DefaultPatchCacheDir(fx.cfg, EditionHonorifics)
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("cache was not populated: %v %v", entries, err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, entries[0].Name()), []byte("not a zstd frame"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("build with corrupt cache: %v %s", err, patchTestErrors(r2))
	}
	if r2.CacheMisses != 1 || r2.CacheHits != 0 {
		t.Fatalf("corrupt cache was trusted: hits=%d misses=%d", r2.CacheHits, r2.CacheMisses)
	}

	for _, unsafe := range []string{
		"../escape.msbt.zst",
		PatchModDir(EditionHonorifics) + "/romfs/Msg/USen/../../escape.msbt.zst",
		"/absolute.msbt.zst",
	} {
		if _, err := buildPatchArchive(PatchModDir(EditionHonorifics), map[string]*builtBank{
			unsafe: {compress: []byte("x")},
		}); err == nil {
			t.Fatalf("unsafe archive path accepted: %q", unsafe)
		}
	}
}

// ---- Optional real-corpus build ---------------------------------------------

func projectRootForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find project root")
		}
		dir = parent
	}
}

// TestBuildPatchLiveCorpus is opt-in because it inventories the private staged
// source (hundreds of megabytes). It proves the production corpus composes;
// the ordinary tests above stay fast and hermetic.
func TestBuildPatchLiveCorpus(t *testing.T) {
	if os.Getenv("FEFW_PATCH_LIVE") != "1" {
		t.Skip("set FEFW_PATCH_LIVE=1 to build against the installed private corpus")
	}
	root := projectRootForTest(t)
	cfg := DefaultConfig()
	cfg.ProjectRoot = root
	cfg.SourceRoot = filepath.Join(root, cfg.SourceRoot)
	cfg.TranslationsDir = filepath.Join(root, cfg.TranslationsDir)
	cfg.EvidenceDir = filepath.Join(root, cfg.EvidenceDir)
	cfg.ReportsDir = filepath.Join(root, cfg.ReportsDir)
	cfg.WorkDir = filepath.Join(root, cfg.WorkDir)

	out := filepath.Join(root, ".local", "work", "patch-build", "live-test")
	res, err := BuildPatch(context.Background(), PatchOptions{
		Config:       cfg,
		Edition:      EditionHonorifics,
		OutputDir:    out,
		DistDir:      filepath.Join(root, ".local", "work", "patch-build", "live-test-dist"),
		BuildVersion: "live-test",
	}, nil)
	if err != nil {
		t.Fatalf("live build: %v", err)
	}
	if !res.OK() {
		t.Fatalf("live build failed: %s", patchTestErrors(res))
	}
	if res.Records == 0 || res.Files == 0 {
		t.Fatalf("live build produced no output: %+v", res)
	}
	if res.ModRoot != PatchModDir(EditionHonorifics) || res.ZipEntries != res.Files {
		t.Fatalf("live package census: mod=%q files=%d zip=%d", res.ModRoot, res.Files, res.ZipEntries)
	}
	if !res.Validation.AssetsGenerated || !res.Validation.BinariesValidated || !res.Validation.PackageAssembled {
		t.Fatalf("live delivery levels: %+v", res.Validation)
	}
	m := readPatchManifest(t, out)
	if m.Package == nil || m.Package.Entries != res.Files || m.Package.Root != res.ModRoot {
		t.Fatalf("live manifest package: %+v", m.Package)
	}
}

// ---- UNBURGER version branding ----------------------------------------------

// unburgerTitleBank reproduces the production System bank shape so the title
// record has its real, stable record id (#1126). The other 1126 entries prove
// version resolution never touches an unrelated slot.
func unburgerTitleBank() patchTestBank {
	const n = 1127
	labels := make([]string, n)
	jp := make([]string, n)
	en := make([]string, n)
	for i := 0; i < n; i++ {
		labels[i] = fmt.Sprintf("L%04d", i)
		jp[i] = fmt.Sprintf("jp %d", i)
		en[i] = fmt.Sprintf("official %d", i)
	}
	labels[1126] = "MID_Title_Previlefe"
	return patchTestBank{Name: "System", Labels: labels, JP: jp, EN: en}
}

func newPatchTitleFixture(t *testing.T) *patchTestFixture {
	t.Helper()
	return newPatchTestFixtureWithBanks(t, []patchTestBank{
		unburgerTitleBank(),
		{
			Name:   "B",
			Labels: []string{"B0", "B1"},
			JP:     []string{"jp b0", "jp b1"},
			EN:     []string{"official b0", "official b1"},
		},
	})
}

// snapshotTree hashes every regular file below dir, keyed by slash-relative
// path, so a build can be proven not to rewrite the canonical corpus.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return relErr
		}
		out[filepath.ToSlash(rel)] = shaBytes(b)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	return out
}

func assertSnapshotUnchanged(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("canonical tree file count changed: %d -> %d", len(before), len(after))
	}
	for rel, want := range before {
		got, ok := after[rel]
		if !ok {
			t.Fatalf("canonical file disappeared: %s", rel)
		}
		if got != want {
			t.Fatalf("canonical file rewritten: %s (%s -> %s)", rel, want, got)
		}
	}
}

// assertUnrelatedTitleSlots proves every non-title slot keeps its official
// text, so the version substitution is strictly record-scoped.
func assertUnrelatedTitleSlots(t *testing.T, texts []string) {
	t.Helper()
	if len(texts) != 1127 {
		t.Fatalf("title bank slot count = %d, want 1127", len(texts))
	}
	for i := 0; i < 1127; i++ {
		if i == 1126 {
			continue
		}
		if want := fmt.Sprintf("official %d", i); texts[i] != want {
			t.Fatalf("unrelated title slot %d changed: %q (want %q)", i, texts[i], want)
		}
	}
}

func TestBuildPatchUnburgerTitleLiteralCompatibility(t *testing.T) {
	fx := newPatchTitleFixture(t)
	fx.setRealEN("System", 1126, strp(UnburgerTitleLiteral))
	fx.writeTranslations()
	ovPath := fx.writeOverlay(nil)
	before := snapshotTree(t, fx.cfg.TranslationsDir)

	for _, edition := range []EnglishEdition{EditionHonorifics, EditionNoHonorifics} {
		t.Run(string(edition), func(t *testing.T) {
			out := filepath.Join(fx.root, "out", "literal-"+string(edition))
			opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
				Config: fx.cfg, Edition: edition, OutputDir: out, BuildVersion: "test-build",
			}
			if edition == EditionNoHonorifics {
				opt.OverlayPath = ovPath
			}
			res, err := BuildPatch(context.Background(), opt, nil)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if !res.OK() {
				t.Fatalf("literal compatibility build failed: %s", patchTestErrors(res))
			}
			if res.ModVersion != "0.0.1-dev" {
				t.Fatalf("result mod version = %q", res.ModVersion)
			}
			texts := readPatchBankTexts(t, out, edition, "System")
			if texts[1126] != UnburgerTitleLiteral {
				t.Fatalf("literal title changed: %q", texts[1126])
			}
			assertUnrelatedTitleSlots(t, texts)
		})
	}
	assertSnapshotUnchanged(t, before, snapshotTree(t, fx.cfg.TranslationsDir))
}

func TestBuildPatchUnburgerTitleTemplateResolution(t *testing.T) {
	fx := newPatchTitleFixture(t)
	fx.setRealEN("System", 1126, strp(UnburgerTitleTemplate))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	ovPath := fx.writeOverlay(nil)
	before := snapshotTree(t, fx.cfg.TranslationsDir)

	for _, edition := range []EnglishEdition{EditionHonorifics, EditionNoHonorifics} {
		t.Run(string(edition), func(t *testing.T) {
			out := filepath.Join(fx.root, "out", "template-"+string(edition))
			opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
				Config: fx.cfg, Edition: edition, OutputDir: out, BuildVersion: "test-build",
			}
			if edition == EditionNoHonorifics {
				opt.OverlayPath = ovPath
			}
			res, err := BuildPatch(context.Background(), opt, nil)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if !res.OK() {
				t.Fatalf("template build failed: %s", patchTestErrors(res))
			}
			if res.ModVersion != "0.0.1-dev" {
				t.Fatalf("result mod version = %q", res.ModVersion)
			}
			texts := readPatchBankTexts(t, out, edition, "System")
			if texts[1126] != "Unburger Mod v0.0.1-dev" {
				t.Fatalf("resolved title = %q", texts[1126])
			}
			assertUnrelatedTitleSlots(t, texts)
			for i, got := range texts {
				if strings.Contains(got, "{{") {
					t.Fatalf("slot %d still contains a placeholder: %q", i, got)
				}
			}
			btexts := readPatchBankTexts(t, out, edition, "B")
			if btexts[0] != "real b0" {
				t.Fatalf("unrelated bank changed: %q", btexts[0])
			}
			m := readPatchManifest(t, out)
			if m.ModVersion != "0.0.1-dev" || m.BuildVersion != "test-build" || m.TargetVersion != "UNKNOWN" {
				t.Fatalf("manifest versions must stay separate: %+v", m)
			}
		})
	}

	// The resolved version is never written back to the canonical corpus.
	assertSnapshotUnchanged(t, before, snapshotTree(t, fx.cfg.TranslationsDir))
	var sh Shard
	raw, err := os.ReadFile(filepath.Join(fx.cfg.TranslationsDir, "unclassified", "System.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &sh); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range sh.Records {
		if r.RecordID == UnburgerTitleRecordID {
			found = true
			if r.Text.RealEN == nil || *r.Text.RealEN != UnburgerTitleTemplate {
				t.Fatalf("canonical template was rewritten: %+v", r.Text.RealEN)
			}
		}
	}
	if !found {
		t.Fatalf("canonical fixture has no %s", UnburgerTitleRecordID)
	}
}

func TestBuildPatchVersionChangeRebuildsOnlyTitleBank(t *testing.T) {
	fx := newPatchTitleFixture(t)
	fx.setRealEN("System", 1126, strp(UnburgerTitleTemplate))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "version-change")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out, BuildVersion: "test-build",
	}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	if r1.CacheMisses != 2 || r1.CacheHits != 0 {
		t.Fatalf("first cache census: hits=%d misses=%d", r1.CacheHits, r1.CacheMisses)
	}
	m1 := readPatchManifest(t, out)
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() || r2.CacheHits != 2 || r2.CacheMisses != 0 {
		t.Fatalf("repeat cache census: %v %+v", err, r2)
	}

	fx.writeVersionFile(t, "0.2.0\n")
	r3, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r3.OK() {
		t.Fatalf("version-change build: %v %s", err, patchTestErrors(r3))
	}
	if r3.ModVersion != "0.2.0" {
		t.Fatalf("result mod version = %q", r3.ModVersion)
	}
	if r3.CacheHits != 1 || r3.CacheMisses != 1 {
		t.Fatalf("version change must rebuild only the title bank: hits=%d misses=%d", r3.CacheHits, r3.CacheMisses)
	}
	if got := readPatchBankTexts(t, out, EditionHonorifics, "System")[1126]; got != "Unburger Mod v0.2.0" {
		t.Fatalf("version change not applied: %q", got)
	}
	m3 := readPatchManifest(t, out)
	if m3.ModVersion != "0.2.0" {
		t.Fatalf("manifest mod version = %q", m3.ModVersion)
	}
	if m3.BuildID == m1.BuildID {
		t.Fatal("mod version change did not change the build fingerprint")
	}
}

func TestBuildPatchVersionChangeKeepsLiteralCompatibility(t *testing.T) {
	fx := newPatchTitleFixture(t)
	fx.setRealEN("System", 1126, strp(UnburgerTitleLiteral))
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "literal-version-change")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out, BuildVersion: "test-build",
	}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() || r1.CacheMisses != 1 {
		t.Fatalf("first build: %v %+v", err, r1)
	}
	fx.writeVersionFile(t, "0.3.0\n")
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("second build: %v %s", err, patchTestErrors(r2))
	}
	if r2.CacheHits != 1 || r2.CacheMisses != 0 {
		t.Fatalf("literal title must not invalidate a bank: hits=%d misses=%d", r2.CacheHits, r2.CacheMisses)
	}
	if got := readPatchBankTexts(t, out, EditionHonorifics, "System")[1126]; got != UnburgerTitleLiteral {
		t.Fatalf("literal compatibility broken: %q", got)
	}
	if m := readPatchManifest(t, out); m.ModVersion != "0.3.0" {
		t.Fatalf("manifest mod version = %q", m.ModVersion)
	}
}

func TestBuildPatchRejectsUnresolvedUnburgerTitle(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  string
	}{
		{"unexpected literal", "Unburger Mod v9", "unexpected UNBURGER title text"},
		{"unknown placeholder", "Unburger Mod v{{TITLE_VERSION}}", "unresolved placeholder"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newPatchTitleFixture(t)
			fx.setRealEN("System", 1126, strp(tc.value))
			fx.writeTranslations()
			out := filepath.Join(fx.root, "out", "bad-title")
			res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
				Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out,
			}, nil)
			if err != nil {
				t.Fatalf("unexpected hard error: %v", err)
			}
			if res == nil || res.OK() {
				t.Fatalf("invalid title was accepted: %+v", res)
			}
			msg := patchTestErrors(res)
			if !strings.Contains(msg, tc.want) || !strings.Contains(msg, UnburgerTitleRecordID) {
				t.Fatalf("failure detail = %q", msg)
			}
			if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
				t.Fatalf("failed build wrote output: %v", statErr)
			}
		})
	}
}

func TestBuildPatchRejectsPlaceholderInUnrelatedRecord(t *testing.T) {
	fx := newPatchTitleFixture(t)
	fx.setRealEN("B", 0, strp("hello {{UNBURGER_VERSION}}"))
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "bad-placeholder")
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out,
	}, nil)
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if res == nil || res.OK() {
		t.Fatalf("unresolved placeholder was accepted: %+v", res)
	}
	msg := patchTestErrors(res)
	if !strings.Contains(msg, "unresolved placeholder") || !strings.Contains(msg, fx.record("B", 0).RecordID) {
		t.Fatalf("failure detail = %q", msg)
	}
}

func TestBuildPatchRequiresValidModVersion(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	out := filepath.Join(fx.root, "out", "version-required")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out,
	}

	if err := os.Remove(filepath.Join(fx.root, ModVersionFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := PatchPreflight(opt); err == nil || !strings.Contains(err.Error(), ModVersionFileName) {
		t.Fatalf("missing %s preflight = %v", ModVersionFileName, err)
	}
	res, err := BuildPatch(context.Background(), opt, nil)
	if err == nil {
		t.Fatalf("missing %s did not fail closed: %+v", ModVersionFileName, res)
	}
	if !strings.Contains(err.Error(), ModVersionFileName) {
		t.Fatalf("missing version error = %v", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("failed build wrote output: %v", statErr)
	}

	fx.writeVersionFile(t, "v1.0\n")
	if _, err := BuildPatch(context.Background(), opt, nil); err == nil || !strings.Contains(err.Error(), "semantic version") {
		t.Fatalf("invalid version error = %v", err)
	}

	fx.writeVersionFile(t, " 1.2.3-beta.1 \n\n")
	got, err := LoadModVersion(fx.root)
	if err != nil {
		t.Fatalf("load trimmed version: %v", err)
	}
	if got != "1.2.3-beta.1" {
		t.Fatalf("trimmed version = %q", got)
	}
}

// TestPatchArchiveNamesEmbedModVersion proves the production ZIP names for both
// editions carry the mod version read from version.txt, keep the existing
// edition identifiers and naming convention, and keep the mod, build and game
// version segments distinct. The mod-version segment must never fall back to a
// placeholder such as "unknown".
func TestPatchArchiveNamesEmbedModVersion(t *testing.T) {
	for _, edition := range []EnglishEdition{EditionHonorifics, EditionNoHonorifics} {
		zipName, err := PatchArchiveName(edition, DefaultPatchVersion, "0.0.1-dev", "UNKNOWN")
		if err != nil {
			t.Fatalf("%s archive name: %v", edition, err)
		}
		want := PatchModDir(edition) + "-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip"
		if zipName != want {
			t.Fatalf("%s archive name = %q, want %q", edition, zipName, want)
		}
		if !strings.HasPrefix(zipName, PatchModDir(edition)+"-build-") {
			t.Fatalf("%s archive name lost the edition prefix: %q", edition, zipName)
		}
		if strings.Contains(strings.ToLower(zipName), "unknown") && strings.Contains(zipName, "-mod-unknown") {
			t.Fatalf("%s archive name carries a placeholder mod segment: %q", edition, zipName)
		}

		exefsName, err := PatchExeFSArchiveName(edition, DefaultPatchVersion, "0.0.1-dev", "UNKNOWN")
		if err != nil {
			t.Fatalf("%s exefs archive name: %v", edition, err)
		}
		wantExeFS := PatchModDir(edition) + "-exefs-patches-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN.zip"
		if exefsName != wantExeFS {
			t.Fatalf("%s exefs archive name = %q, want %q", edition, exefsName, wantExeFS)
		}

		manifestName, err := PatchManifestDistName(edition, DefaultPatchVersion, "0.0.1-dev", "UNKNOWN")
		if err != nil {
			t.Fatalf("%s manifest name: %v", edition, err)
		}
		wantManifest := PatchModDir(edition) + "-build-fefw-patch-v1-mod-0.0.1-dev-game-UNKNOWN-BUILD_MANIFEST.json"
		if manifestName != wantManifest {
			t.Fatalf("%s manifest name = %q, want %q", edition, manifestName, wantManifest)
		}
	}

	// The game version segment must stay independent of the mod version, and a
	// real game target must coexist with the mod segment.
	zipName, err := PatchArchiveName(EditionHonorifics, DefaultPatchVersion, "1.2.3", "1.0.0")
	if err != nil {
		t.Fatalf("archive name: %v", err)
	}
	if strings.Count(zipName, "-mod-") != 1 || !strings.Contains(zipName, "-mod-1.2.3-game-1.0.0") {
		t.Fatalf("mod and game version segments are not separate: %q", zipName)
	}
}

// TestLoadModVersionAcceptsWhitespaceAndNewlines pins the trimming contract:
// a trailing newline or surrounding whitespace never leaks into the version or
// the archive name.
func TestLoadModVersionAcceptsWhitespaceAndNewlines(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
		// segment is the mod segment expected in the archive name when it
		// differs from want (build metadata "+" becomes "_" so the name stays
		// filesystem-safe); empty means it equals want.
		segment string
	}{
		{"trailing newline", "0.0.1-dev\n", "0.0.1-dev", ""},
		{"crlf", "0.0.1-dev\r\n", "0.0.1-dev", ""},
		{"surrounding spaces", "  1.2.3  \n", "1.2.3", ""},
		{"blank lines", "\n\n 2.0.0-rc.1 \n\n", "2.0.0-rc.1", ""},
		{"build metadata", "0.1.0+build.5\n", "0.1.0+build.5", "0.1.0_build.5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, ModVersionFileName), []byte(tc.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := LoadModVersion(root)
			if err != nil {
				t.Fatalf("LoadModVersion: %v", err)
			}
			if got != tc.want {
				t.Fatalf("version = %q, want %q", got, tc.want)
			}
			segment := tc.segment
			if segment == "" {
				segment = tc.want
			}
			// The trimmed value must survive into the archive name unchanged
			// (apart from the documented "+" -> "_" filesystem mapping).
			zipName, err := PatchArchiveName(EditionHonorifics, DefaultPatchVersion, got, "UNKNOWN")
			if err != nil {
				t.Fatalf("archive name: %v", err)
			}
			if !strings.Contains(zipName, "-mod-"+segment+"-game-") {
				t.Fatalf("archive name %q does not embed the version segment %q", zipName, segment)
			}
		})
	}
}

// TestLoadModVersionFailsClosed pins the negative cases. Every one must name the
// exact expected path and must never produce a buildable version or a ZIP name.
func TestLoadModVersionFailsClosed(t *testing.T) {
	cases := []struct {
		name     string
		raw      *string // nil means the file is absent
		wantPart string
	}{
		{"missing", nil, "is missing"},
		{"empty", strp(""), "is empty"},
		{"whitespace only", strp("  \n\t\n"), "is empty"},
		{"leading v", strp("v1.0\n"), "not a valid semantic version"},
		{"two components", strp("1.0\n"), "not a valid semantic version"},
		{"unknown literal", strp("unknown\n"), "not a valid semantic version"},
		{"leading zero", strp("01.0.0\n"), "not a valid semantic version"},
		{"path separator", strp("1.0.0/../../etc/passwd\n"), "not a valid semantic version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.raw != nil {
				if err := os.WriteFile(filepath.Join(root, ModVersionFileName), []byte(*tc.raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := LoadModVersion(root)
			if err == nil {
				t.Fatalf("invalid version was accepted")
			}
			msg := err.Error()
			if !strings.Contains(msg, ModVersionFileName) || !strings.Contains(msg, filepath.Join(root, ModVersionFileName)) {
				t.Fatalf("error does not name the exact expected path: %v", err)
			}
			if !strings.Contains(msg, tc.wantPart) {
				t.Fatalf("error %q lacks %q", msg, tc.wantPart)
			}
			if strings.Contains(msg, "does not exist") {
				t.Fatalf("error is a generic os error, not actionable: %v", err)
			}
		})
	}
}

// TestLoadModVersionRejectsCompetingBareVersionFile proves a bare "version"
// file beside version.txt is a hard error rather than a silent precedence
// choice, so there is exactly one authoritative version source.
func TestLoadModVersionRejectsCompetingBareVersionFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ModVersionFileName), []byte("0.0.1-dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, bareVersionFileName), []byte("9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadModVersion(root)
	if err == nil {
		t.Fatal("ambiguous version source was accepted")
	}
	for _, want := range []string{ModVersionFileName, bareVersionFileName, "ambiguous"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err.Error(), want)
		}
	}
	// Removing the competing file restores the single authoritative source.
	if err := os.Remove(filepath.Join(root, bareVersionFileName)); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadModVersion(root); err != nil || got != "0.0.1-dev" {
		t.Fatalf("single source = %q, %v", got, err)
	}
}

// TestPatchArchiveNameRejectsEmptyModVersion proves the name builders refuse a
// missing mod version instead of emitting a placeholder or a default segment.
func TestPatchArchiveNameRejectsEmptyModVersion(t *testing.T) {
	builders := map[string]func(string) (string, error){
		"archive": func(v string) (string, error) {
			return PatchArchiveName(EditionHonorifics, DefaultPatchVersion, v, "UNKNOWN")
		},
		"exefs": func(v string) (string, error) {
			return PatchExeFSArchiveName(EditionHonorifics, DefaultPatchVersion, v, "UNKNOWN")
		},
		"manifest": func(v string) (string, error) {
			return PatchManifestDistName(EditionHonorifics, DefaultPatchVersion, v, "UNKNOWN")
		},
		"fps": func(v string) (string, error) {
			return PatchFPSArchiveName(DefaultPatchVersion, v, "UNKNOWN")
		},
	}
	badValues := []string{"", "   ", "unknown", "v1.0", "1.0"}
	for label, build := range builders {
		for _, v := range badValues {
			if got, err := build(v); err == nil {
				t.Fatalf("%s accepted mod version %q and produced %q", label, v, got)
			} else if !strings.Contains(err.Error(), "mod version") {
				t.Fatalf("%s error for %q does not mention the mod version: %v", label, v, err)
			}
		}
	}
}

// TestBuildPatchEmbedsModVersionInBothEditionArchives is the end-to-end
// regression: it builds each edition and asserts the file that actually lands
// in the dist directory carries the real version, not a placeholder.
func TestBuildPatchEmbedsModVersionInBothEditionArchives(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	overlay := fx.writeOverlay(nil)
	// A version different from both the default and the fixture default proves
	// the value is read at build time rather than hardcoded.
	fx.writeVersionFile(t, "  1.4.0-rc.2\n\n")

	distDir := filepath.Join(fx.root, filepath.FromSlash(patchDistRel))
	for _, edition := range []EnglishEdition{EditionHonorifics, EditionNoHonorifics} {
		t.Run(string(edition), func(t *testing.T) {
			out := filepath.Join(fx.root, "out", "modver-"+string(edition))
			opt := PatchOptions{
				SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
				Config:        fx.cfg,
				Edition:       edition,
				OutputDir:     out,
				OverlayPath:   overlay,
				BuildVersion:  DefaultPatchVersion,
				TargetVersion: "UNKNOWN",
			}
			res, err := BuildPatch(context.Background(), opt, nil)
			if err != nil || !res.OK() {
				t.Fatalf("%s build: %v %s", edition, err, patchTestErrors(res))
			}
			if res.ModVersion != "1.4.0-rc.2" {
				t.Fatalf("%s result mod version = %q", edition, res.ModVersion)
			}
			wantName := PatchModDir(edition) + "-build-fefw-patch-v1-mod-1.4.0-rc.2-game-UNKNOWN.zip"
			if res.ZipName != wantName || res.ZipPath != patchDistRel+"/"+wantName {
				t.Fatalf("%s produced archive %q (%q), want %q", edition, res.ZipName, res.ZipPath, wantName)
			}
			if strings.Contains(strings.ToLower(res.ZipName), "unknown.zip") && !strings.Contains(res.ZipName, "game-UNKNOWN") {
				t.Fatalf("%s archive name is a placeholder: %q", edition, res.ZipName)
			}
			if strings.Contains(res.ZipName, "-mod-unknown") ||
				strings.Contains(res.ZipName, "-mod-fefw-patch-v1") ||
				!strings.Contains(res.ZipName, "-mod-1.4.0-rc.2-") {
				t.Fatalf("%s archive name does not carry the mod version: %q", edition, res.ZipName)
			}
			published, err := os.Stat(filepath.Join(distDir, wantName))
			if err != nil {
				t.Fatalf("%s archive is not on disk as %q: %v", edition, wantName, err)
			}
			if published.Size() <= 0 {
				t.Fatalf("%s archive is empty", edition)
			}
			// The manifest written by the build must record the same version and
			// keep it separate from build and target versions.
			man := readPatchManifest(t, out)
			if man.ModVersion != "1.4.0-rc.2" || man.BuildVersion != DefaultPatchVersion || man.TargetVersion != "UNKNOWN" {
				t.Fatalf("%s manifest versions must stay separate: %+v", edition, man)
			}
			if man.Package == nil || man.Package.Name != wantName {
				t.Fatalf("%s manifest package name: %+v", edition, man.Package)
			}
			// The version is not a game/source identity.
			if man.Source.GameVersion != "UNKNOWN" || man.Source.TitleID != "UNKNOWN" {
				t.Fatalf("%s mod version leaked into game identity: %+v", edition, man.Source)
			}
		})
	}

	// No placeholder archive may remain beside the real deliverables.
	entries, err := os.ReadDir(distDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "-mod-unknown") {
			t.Fatalf("a placeholder archive was published: %q", e.Name())
		}
	}
}

// TestBuildPatchMissingVersionNeverPublishesZip proves a build with no usable
// version fails before publishing anything, so no placeholder ZIP can exist.
func TestBuildPatchMissingVersionNeverPublishesZip(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	if err := os.Remove(filepath.Join(fx.root, ModVersionFileName)); err != nil {
		t.Fatal(err)
	}
	distDir := filepath.Join(fx.root, filepath.FromSlash(patchDistRel))
	out := filepath.Join(fx.root, "out", "missing-version")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out,
	}
	if _, err := PatchPreflight(opt); err == nil || !strings.Contains(err.Error(), ModVersionFileName) {
		t.Fatalf("preflight did not reject the missing version: %v", err)
	}
	if _, err := BuildPatch(context.Background(), opt, nil); err == nil {
		t.Fatal("build accepted a missing version")
	}
	if entries, err := os.ReadDir(distDir); err == nil {
		for _, e := range entries {
			t.Fatalf("a failed versionless build published %q", e.Name())
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a failed versionless build wrote its output tree: %v", err)
	}
}

// ---- Opt-in 60 FPS packaging ------------------------------------------------

// The default fixture build is pinned byte-for-byte so a regression that adds
// any FPS record to a default build fails immediately. The values were captured
// from the pre-change builder with the same fixture and voice stub.
const (
	baselineDefaultZipSHA      = "33d49e1fb859144e41a0e5399fc1b95cd0862649f67e003dba078022dcda73f2"
	baselineDefaultExeFSZipSHA = "283a825fefcc0a5ae4a218d78c3f3b051a3d2f68881c10586728a96a090b393d"
	baselineDefaultManifestSHA = "36234b25f3598ae6d4ba5f895b71bc26be6662b6c35ebceaacb68c48315daccb"
	baselineDefaultManifestLen = 4681
)

// stubFPS60ExeFSPatch returns the pinned 139-byte round-12 artifact without
// reading the private executable. Production uses BuildFPS60ExeFSPatch, which
// authenticates the image and the same artifact SHA-256.
func stubFPS60ExeFSPatch() (*ExeFSFPSPatch, []byte) {
	data := buildFPS60IPS(fps60Replacements())
	return &ExeFSFPSPatch{
		Module:     fps60Module,
		BuildID:    fps60BuildID,
		SourceSHA:  fps60SourceSHA256,
		SourceSize: fps60SourceSize,
		Format:     fps60PatchFormat,
		PatchSet:   fps60PatchSet,
		FileName:   fps60BuildIDFile + ".ips",
		SHA256:     shaBytes(data),
		Size:       int64(len(data)),
	}, data
}

func useVoiceAndFPSStubs(t *testing.T) {
	t.Helper()
	originalVoice := buildVoiceExeFSPatchForBuild
	originalFPS := buildFPSExeFSPatchForBuild
	buildVoiceExeFSPatchForBuild = func(_ Config, modRoot string) (*ExeFSVoicePatch, []byte, error) {
		patch, data := stubVoiceExeFSPatch(modRoot)
		return patch, data, nil
	}
	buildFPSExeFSPatchForBuild = func(Config) (*ExeFSFPSPatch, []byte, error) {
		patch, data := stubFPS60ExeFSPatch()
		return patch, data, nil
	}
	t.Cleanup(func() {
		buildVoiceExeFSPatchForBuild = originalVoice
		buildFPSExeFSPatchForBuild = originalFPS
	})
}

func defaultFPSFixture(t *testing.T) *patchTestFixture {
	t.Helper()
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.setRealEN("B", 0, strp("real b0"))
	fx.writeTranslations()
	return fx
}

func assertDirectDistArtifact(t *testing.T, res *PatchResult, p, wantName string) {
	t.Helper()
	prefix := patchDistRel + "/"
	if !strings.HasPrefix(p, prefix) {
		t.Fatalf("artifact %q is not in %s", p, patchDistRel)
	}
	rest := strings.TrimPrefix(p, prefix)
	if rest != wantName || strings.Contains(rest, "/") {
		t.Fatalf("artifact %q is not directly named %q in %s", p, wantName, patchDistRel)
	}
}

func readArchiveEntries(t *testing.T, full string) map[string][]byte {
	t.Helper()
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[f.Name] = body
	}
	return entries
}

func TestBuildPatchDefaultHasNoFPSAndKeepsBaselineBytes(t *testing.T) {
	fx := defaultFPSFixture(t)
	overlay := fx.writeOverlay(nil)
	useVoiceAndFPSStubs(t)

	originalFPS := buildFPSExeFSPatchForBuild
	buildFPSExeFSPatchForBuild = func(Config) (*ExeFSFPSPatch, []byte, error) {
		t.Fatal("the default build must not call the FPS producer")
		return nil, nil, nil
	}
	defer func() { buildFPSExeFSPatchForBuild = originalFPS }()

	build := func(out string) *PatchResult {
		res, err := BuildPatch(context.Background(), PatchOptions{
			SkipVoiceRomFSPatch: true,
			Config:              fx.cfg,
			Edition:             EditionHonorifics,
			OutputDir:           out,
			OverlayPath:         overlay,
			BuildVersion:        "baseline",
			TargetVersion:       "UNKNOWN",
		}, nil)
		if err != nil || !res.OK() {
			t.Fatalf("default build: %v %s", err, patchTestErrors(res))
		}
		return res
	}

	res := build(filepath.Join(fx.root, "out", "default-fps-off-1"))
	if res.FPS60Path != "" || res.FPS60ArchivePath != "" || res.FPS60SHA != "" {
		t.Fatalf("default build produced FPS metadata: %+v", res)
	}
	if res.ZipSHA != baselineDefaultZipSHA || res.ZipSize != 1277 {
		t.Fatalf("default edition archive changed: sha=%s size=%d", res.ZipSHA, res.ZipSize)
	}
	if res.ExeFSArchiveSHA != baselineDefaultExeFSZipSHA || res.ExeFSArchiveSize != 321 {
		t.Fatalf("default exefs archive changed: sha=%s size=%d", res.ExeFSArchiveSHA, res.ExeFSArchiveSize)
	}
	manRaw, err := os.ReadFile(filepath.Join(fx.root, "out", "default-fps-off-1", PatchManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if shaBytes(manRaw) != baselineDefaultManifestSHA || len(manRaw) != baselineDefaultManifestLen {
		t.Fatalf("default manifest changed: sha=%s len=%d", shaBytes(manRaw), len(manRaw))
	}

	distDir := filepath.Join(fx.root, filepath.FromSlash(patchDistRel))
	distEntries, err := os.ReadDir(distDir)
	if err != nil {
		t.Fatal(err)
	}
	baseZip, err := PatchArchiveName(EditionHonorifics, "baseline", patchTestModVersion, "UNKNOWN")
	if err != nil {
		t.Fatalf("archive name: %v", err)
	}
	baseExeFS, err := PatchExeFSArchiveName(EditionHonorifics, "baseline", patchTestModVersion, "UNKNOWN")
	if err != nil {
		t.Fatalf("exefs archive name: %v", err)
	}
	baseManifest, err := PatchManifestDistName(EditionHonorifics, "baseline", patchTestModVersion, "UNKNOWN")
	if err != nil {
		t.Fatalf("manifest name: %v", err)
	}
	wantDist := map[string]bool{
		baseZip:      true,
		baseExeFS:    true,
		baseManifest: true,
	}
	seenDist := map[string]bool{}
	for _, e := range distEntries {
		if e.IsDir() {
			t.Fatalf("dist contains a directory %q; all final artifacts must be flat", e.Name())
		}
		seenDist[e.Name()] = true
		if !wantDist[e.Name()] {
			t.Fatalf("default build wrote an unexpected dist file %q", e.Name())
		}
		if strings.Contains(strings.ToUpper(e.Name()), "FPS") {
			t.Fatalf("default build wrote an FPS-named artifact %q", e.Name())
		}
	}
	if len(seenDist) != len(wantDist) {
		t.Fatalf("default dist files=%v, want %v", seenDist, wantDist)
	}

	voiceData := buildVoiceExeFSIPS(voiceExeFSReplacements)
	for _, root := range []string{filepath.Join(fx.root, "out", "default-fps-off-1"), distDir} {
		err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".ips") {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if shaBytes(data) == fps60ArtifactSHA256 {
				t.Fatalf("default build contains the FPS artifact at %s", p)
			}
			if !bytes.Equal(data, voiceData) {
				t.Fatalf("default build contains an unexpected IPS at %s (%d bytes)", p, len(data))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	man := readPatchManifest(t, filepath.Join(fx.root, "out", "default-fps-off-1"))
	entries, _ := readPatchArchive(t, fx.root, man.Package)
	for name := range entries {
		if strings.Contains(strings.ToUpper(name), "FPS60") {
			t.Fatalf("default edition archive contains an FPS path %q", name)
		}
	}

	res2 := build(filepath.Join(fx.root, "out", "default-fps-off-2"))
	if res2.ZipSHA != res.ZipSHA || res2.ExeFSArchiveSHA != res.ExeFSArchiveSHA || res2.ManifestSHA != res.ManifestSHA {
		t.Fatalf("default build is not deterministic: %s/%s/%s", res2.ZipSHA, res2.ExeFSArchiveSHA, res2.ManifestSHA)
	}
}

func TestBuildPatchFPSOptInEmitsExactRound12Artifact(t *testing.T) {
	fx := defaultFPSFixture(t)
	overlay := fx.writeOverlay(nil)
	useVoiceAndFPSStubs(t)

	build := func(out string) *PatchResult {
		res, err := BuildPatch(context.Background(), PatchOptions{
			SkipVoiceRomFSPatch: true,
			Config:              fx.cfg,
			Edition:             EditionHonorifics,
			OutputDir:           out,
			OverlayPath:         overlay,
			BuildVersion:        "fps-on",
			TargetVersion:       "UNKNOWN",
			BuildFPS:            true,
		}, nil)
		if err != nil || !res.OK() {
			t.Fatalf("fps build: %v %s", err, patchTestErrors(res))
		}
		return res
	}

	res := build(filepath.Join(fx.root, "out", "fps-on-1"))
	if res.FPS60SHA != fps60ArtifactSHA256 || res.FPS60Size != 139 {
		t.Fatalf("fps artifact identity: sha=%s size=%d", res.FPS60SHA, res.FPS60Size)
	}
	fpsName := PatchFPSIPSName(fps60BuildID)
	assertDirectDistArtifact(t, res, res.FPS60Path, fpsName)
	fpsArchiveName, nameErr := PatchFPSArchiveName("fps-on", patchTestModVersion, "UNKNOWN")
	if nameErr != nil {
		t.Fatalf("fps archive name: %v", nameErr)
	}
	fpsManifestName, nameErr := PatchManifestDistName(EditionHonorifics, "fps-on", patchTestModVersion, "UNKNOWN")
	if nameErr != nil {
		t.Fatalf("manifest name: %v", nameErr)
	}
	assertDirectDistArtifact(t, res, res.FPS60ArchivePath, fpsArchiveName)
	assertDirectDistArtifact(t, res, res.ManifestDistPath, fpsManifestName)

	fpsBytes, err := os.ReadFile(filepath.Join(fx.root, filepath.FromSlash(res.FPS60Path)))
	if err != nil {
		t.Fatal(err)
	}
	if len(fpsBytes) != 139 || shaBytes(fpsBytes) != fps60ArtifactSHA256 {
		t.Fatalf("published FPS IPS: size=%d sha=%s", len(fpsBytes), shaBytes(fpsBytes))
	}
	if !bytes.Equal(fpsBytes, buildFPS60IPS(fps60Replacements())) {
		t.Fatal("published FPS IPS differs from the pinned round-12 plan")
	}

	fpsEntries := readArchiveEntries(t, filepath.Join(fx.root, filepath.FromSlash(res.FPS60ArchivePath)))
	fpsInstall := path.Join(patchFPSModRoot, "exefs", fps60BuildIDFile+".ips")
	if len(fpsEntries) != 1 {
		t.Fatalf("fps archive entries=%d: %v", len(fpsEntries), fpsEntries)
	}
	if !bytes.Equal(fpsEntries[fpsInstall], fpsBytes) {
		t.Fatalf("fps archive does not contain the exact IPS at %q", fpsInstall)
	}

	manPath := filepath.Join(fx.root, "out", "fps-on-1", PatchManifestName)
	manRaw, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	distMan, err := os.ReadFile(filepath.Join(fx.root, filepath.FromSlash(res.ManifestDistPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(distMan, manRaw) {
		t.Fatal("dist manifest copy differs from the build-tree manifest")
	}

	// The opt-in artifact must not change or enter either edition archive.
	if res.ZipSHA != baselineDefaultZipSHA || res.ExeFSArchiveSHA != baselineDefaultExeFSZipSHA {
		t.Fatalf("opt-in build changed an edition archive: zip=%s exefs=%s", res.ZipSHA, res.ExeFSArchiveSHA)
	}
	man := readPatchManifest(t, filepath.Join(fx.root, "out", "fps-on-1"))
	editionEntries, _ := readPatchArchive(t, fx.root, man.Package)
	for name := range editionEntries {
		if strings.Contains(strings.ToUpper(name), "FPS60") {
			t.Fatalf("edition archive contains the FPS artifact %q", name)
		}
	}
	exefsEntries := readArchiveEntries(t, filepath.Join(fx.root, filepath.FromSlash(res.ExeFSArchivePath)))
	for name := range exefsEntries {
		if strings.Contains(strings.ToUpper(name), "FPS60") {
			t.Fatalf("exefs archive contains the FPS artifact %q", name)
		}
	}

	res2 := build(filepath.Join(fx.root, "out", "fps-on-2"))
	if res2.FPS60SHA != res.FPS60SHA || res2.FPS60ArchiveSHA != res.FPS60ArchiveSHA {
		t.Fatalf("fps build is not deterministic: %s/%s", res2.FPS60SHA, res2.FPS60ArchiveSHA)
	}
	if res2.ManifestDistSHA != res.ManifestDistSHA {
		t.Fatalf("manifest copy is not deterministic: %s/%s", res2.ManifestDistSHA, res.ManifestDistSHA)
	}
}

func TestBuildPatchRejectsFPSArtifactThatDiffersFromVerifiedBytes(t *testing.T) {
	fx := defaultFPSFixture(t)
	overlay := fx.writeOverlay(nil)
	useVoiceAndFPSStubs(t)

	buildFPSExeFSPatchForBuild = func(Config) (*ExeFSFPSPatch, []byte, error) {
		data := []byte("not-the-verified-artifact")
		return &ExeFSFPSPatch{
			Module: fps60Module, BuildID: fps60BuildID, SourceSHA: fps60SourceSHA256,
			SourceSize: fps60SourceSize, Format: fps60PatchFormat, PatchSet: fps60PatchSet,
			FileName: fps60BuildIDFile + ".ips", SHA256: shaBytes(data), Size: int64(len(data)),
		}, data, nil
	}

	out := filepath.Join(fx.root, "out", "fps-bad")
	res, err := BuildPatch(context.Background(), PatchOptions{
		SkipVoiceRomFSPatch: true,
		Config:              fx.cfg,
		Edition:             EditionHonorifics,
		OutputDir:           out,
		OverlayPath:         overlay,
		BuildVersion:        "fps-bad",
		TargetVersion:       "UNKNOWN",
		BuildFPS:            true,
	}, nil)
	if err != nil {
		t.Fatalf("unexpected setup error: %v", err)
	}
	if res.OK() || !strings.Contains(patchTestErrors(res), "does not match the verified") {
		t.Fatalf("wrong FPS artifact was not rejected: %s", patchTestErrors(res))
	}
	distDir := filepath.Join(fx.root, filepath.FromSlash(patchDistRel))
	if entries, err := os.ReadDir(distDir); err == nil {
		for _, e := range entries {
			if strings.Contains(strings.ToUpper(e.Name()), "FPS") {
				t.Fatalf("rejected build wrote an FPS artifact %q", e.Name())
			}
		}
	}
}
