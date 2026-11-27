package importer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSyncCanonicalManifestToleratesLegacyCaseDistinctCorpus pins the current
// contract: manifest sync must keep working against an installed corpus that
// still contains a legacy case-distinct shard pair, because the layout migration
// is an editorial decision applied on its own schedule. The import/build path
// and the standalone candidate verifier are what enforce case-neutral output.
func TestSyncCanonicalManifestToleratesLegacyCaseDistinctCorpus(t *testing.T) {
	dir := t.TempDir()
	trans := filepath.Join(dir, "translations")
	upper := "other/library-guide/MID_LGV_Divination_Result/Divination.json"
	lower := "other/library-guide/MID_LGV_Divination_result/Divination.json"
	shardBody := []byte(`{"schema_version":1,"records":[]}` + "\n")
	var files []ManifestFile
	for _, rel := range []string{upper, lower} {
		full := filepath.Join(trans, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, shardBody, 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, ManifestFile{Path: rel, SHA256: shaBytes(shardBody), Records: 0, Type: "unclassified"})
	}
	man := Manifest{SchemaVersion: 1, Files: files}
	man.Counts = ManifestCounts{Files: len(files), ByType: map[string]int{}, ByReviewStatus: map[string]int{}}
	raw, err := marshalDeterministic(man)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trans, "manifest.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{ProjectRoot: dir, TranslationsDir: trans}
	res, err := SyncCanonicalManifest(context.Background(), cfg, nil, EditionHonorifics, "", nil)
	if err != nil {
		t.Fatalf("unexpected setup error: %v", err)
	}
	joined := strings.Join(res.Errors, "\n")
	if strings.Contains(joined, "letter case") {
		t.Fatalf("manifest sync must not hard-fail on a legacy case-distinct pair: %s", joined)
	}
	if _, after := readPatchManifestFile(t, cfg); string(after) != string(raw) {
		t.Fatal("manifest changed on a legacy case-distinct corpus")
	}
}

// TestCheckShardPathCaseCollisionsReportsSortOrder pins the deterministic order
// of the reported groups so evidence files are stable.
func TestCheckShardPathCaseCollisionsReportsSortOrder(t *testing.T) {
	paths := []string{
		"b/z.json", "B/Z.json",
		"a/y.json", "A/Y.json",
	}
	got := CheckShardPathCaseCollisions(paths)
	if len(got) != 2 {
		t.Fatalf("groups=%v", got)
	}
	if got[0][0] != "A/Y.json" || got[1][0] != "B/Z.json" {
		t.Fatalf("unstable order: %v", got)
	}
}

// TestLibraryGuideGroupKeyMatchesSourceFamilies pins the exact grouping key for
// the label families that produced the case-distinct directories.
func TestLibraryGuideGroupKeyMatchesSourceFamilies(t *testing.T) {
	cases := []struct{ label, want string }{
		{"MID_LGV_Divination_Result_m01", "MID_LGV_Divination_Result"},
		{"MID_LGV_Divination_Result_m64_002", "MID_LGV_Divination_Result"},
		{"MID_LGV_Divination_result_Reaction_m04", "MID_LGV_Divination_result"},
		{"MID_LGV_Divination_result_Customer_Reaction_m03_001", "MID_LGV_Divination_result"},
		{"MID_LGA_1KAI_c01", "MID_LGA_1KAI_c01"},
		{"MID_LGV_SQID_KAI_x", "MID_LGV_SQID_KAI"},
		{"MID_LGV_Audience_Talk1", "MID_LGV_Audience_Talk1"},
		{"MID_LGV", "MID_LGV"},
	}
	for _, c := range cases {
		if got := libraryGuideGroupKey(c.label); got != c.want {
			t.Errorf("libraryGuideGroupKey(%q) = %q, want %q", c.label, got, c.want)
		}
	}
}

func TestLibraryGuideDirNameIsCaseIndependentForDivination(t *testing.T) {
	upper, lower := "MID_LGV_Divination_Result", "MID_LGV_Divination_result"
	if upper == lower {
		t.Fatal("fixture keys must differ by case for this test")
	}
	du := LibraryGuideDirName(upper)
	dl := LibraryGuideDirName(lower)
	if du != "MID_LGV_Divination_Result" {
		t.Fatalf("capital-Result directory changed: %q", du)
	}
	if dl != "MID_LGV_Divination_Reactions" {
		t.Fatalf("lower-case result directory = %q, want MID_LGV_Divination_Reactions", dl)
	}
	if du == dl {
		t.Fatalf("mapping did not disambiguate: both %q", du)
	}
	// The mapping must not be case-dependent itself.
	if differentFold(du, dl) == false {
		t.Fatalf("%q and %q fold together", du, dl)
	}
}

func differentFold(a, b string) bool {
	return len(a) != len(b) || toLowerASCII(a) != toLowerASCII(b)
}

func toLowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func TestCheckShardPathCaseCollisions(t *testing.T) {
	clean := []string{
		"other/library-guide/MID_LGV_Divination_Result/Divination.json",
		"other/library-guide/MID_LGV_Divination_Reactions/Divination.json",
	}
	if got := CheckShardPathCaseCollisions(clean); len(got) != 0 {
		t.Fatalf("mapped pair reported as colliding: %v", got)
	}
	broken := []string{
		"other/library-guide/MID_LGV_Divination_Result/Divination.json",
		"other/library-guide/MID_LGV_Divination_result/Divination.json",
	}
	got := CheckShardPathCaseCollisions(broken)
	if len(got) != 1 || len(got[0]) != 2 {
		t.Fatalf("collision not reported: %v", got)
	}
}

// TestClassifyDivinationShardDirectories proves the grouping rule itself, not
// just the helper: the two case-distinct source families must land in
// case-insensitively distinct shard paths while record indices are untouched.
func TestClassifyDivinationShardDirectories(t *testing.T) {
	labels := []string{
		"MID_LGV_Divination_Start_TypeA_m01",
		"MID_LGV_Divination_Result_m01",
		"MID_LGV_Divination_Result_m01_001",
		"MID_LGV_Divination_result_Reaction_m04",
		"MID_LGV_Divination_result_Reaction_m04_001",
	}
	bank := classifySide(labels...)
	groups, cl := ClassifyBank(bank, recordsFor(bank), &P01BContext{})
	if cl.Category != "other" {
		t.Fatalf("category=%s", cl.Category)
	}
	byDir := map[string][]int{}
	for _, g := range groups {
		for _, i := range g.Indices {
			byDir[g.Path] = append(byDir[g.Path], i)
		}
	}
	upper := "other/library-guide/MID_LGV_Divination_Result/A.json"
	lower := "other/library-guide/MID_LGV_Divination_Reactions/A.json"
	if len(byDir[upper]) != 2 {
		t.Fatalf("capital family indices = %v, want 2", byDir[upper])
	}
	if len(byDir[lower]) != 2 {
		t.Fatalf("reaction family indices = %v, want 2", byDir[lower])
	}
	if byDir[upper][0] != 1 || byDir[upper][1] != 2 {
		t.Fatalf("capital family indices moved: %v", byDir[upper])
	}
	if byDir[lower][0] != 3 || byDir[lower][1] != 4 {
		t.Fatalf("reaction family indices moved: %v", byDir[lower])
	}
	var paths []string
	for p := range byDir {
		paths = append(paths, p)
	}
	if coll := CheckShardPathCaseCollisions(paths); len(coll) != 0 {
		t.Fatalf("classification produced a case collision: %v", coll)
	}
}

// TestBuildP01BRejectsCaseCollidingShardPaths proves the builder fails closed
// if a future grouping rule set ever emits two paths that differ only by case.
func TestBuildP01BRejectsCaseCollidingShardPaths(t *testing.T) {
	shards := map[string][]byte{
		"other/x/A.json": []byte(`{"schema_version":1,"records":[]}`),
		"other/X/A.json": []byte(`{"schema_version":1,"records":[]}`),
	}
	if err := checkShardPathCollisions(shards); err == nil {
		t.Fatal("case-colliding shard paths were accepted")
	}
	one := map[string][]byte{"other/x/A.json": []byte(`{"schema_version":1,"records":[]}`)}
	if err := checkShardPathCollisions(one); err != nil {
		t.Fatalf("clean build rejected: %v", err)
	}
}

// TestLibraryGuideMappingPreservesRecordIdentity proves that a group key rename
// changes only the shard directory: the generated record ids are still derived
// from the original game label and index.
func TestLibraryGuideMappingPreservesRecordIdentity(t *testing.T) {
	labels := []string{"MID_LGV_Divination_result_Reaction_m04"}
	bank := classifySide(labels...)
	records := recordsFor(bank)
	groups, _ := ClassifyBank(bank, records, &P01BContext{})
	if len(groups) != 1 {
		t.Fatalf("groups=%d", len(groups))
	}
	if groups[0].Path != "other/library-guide/MID_LGV_Divination_Reactions/A.json" {
		t.Fatalf("path=%s", groups[0].Path)
	}
	idx := groups[0].Indices[0]
	rec := records[idx]
	rec.Function = groups[0].Function
	want := makeRecordID(bank.Name, "MID_LGV_Divination_result_Reaction_m04", 0, 1)
	if rid := makeRecordID(bank.Name, rec.Source.Label, rec.Source.EntryIndex, 1); rid != want {
		t.Fatalf("record id changed: %s != %s", rid, want)
	}
	sh := Shard{SchemaVersion: 1, Records: []Record{rec}}
	b, err := marshalDeterministic(sh)
	if err != nil {
		t.Fatal(err)
	}
	var back Shard
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Records[0].Source.Label != "MID_LGV_Divination_result_Reaction_m04" {
		t.Fatalf("label rewritten: %s", back.Records[0].Source.Label)
	}
}
