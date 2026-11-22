package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fefw/internal/importer"
)

const sampleRecord = `{
  "record_id": "r1",
  "source": {"platform": "switch2", "bank": "Test"},
  "context": {},
  "function": "unclassified",
  "text": {"jp": "source", "official_en": "official", "real_en": null},
  "review": {"status": "UNREVIEWED"}
}`

func writeTestCorpus(t *testing.T, records ...string) (root string, shard string) {
	t.Helper()
	root = t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("0.0.1-dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "translations")
	if err := os.MkdirAll(filepath.Join(dir, "unclassified"), 0o755); err != nil {
		t.Fatal(err)
	}
	shard = filepath.Join(dir, "unclassified", "Test.json")
	if len(records) == 0 {
		records = []string{sampleRecord}
	}
	var raw []json.RawMessage
	for _, r := range records {
		raw = append(raw, json.RawMessage(r))
	}
	body, err := json.MarshalIndent(map[string]any{"schema_version": 1, "records": raw}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	if err := os.WriteFile(shard, body, 0o644); err != nil {
		t.Fatal(err)
	}
	man := &importer.Manifest{
		SchemaVersion: 1,
		Counts: importer.ManifestCounts{
			Files: 1, Records: len(raw), JP: len(raw), OfficialEN: len(raw),
			ByType:            map[string]int{"unclassified": len(raw)},
			ByReviewStatus:    map[string]int{"UNREVIEWED": len(raw)},
			MissingJP:         0,
			MissingOfficialEN: 0,
		},
		Files: []importer.ManifestFile{{
			Path: "unclassified/Test.json", SHA256: shaBytes(body), Records: len(raw), Type: "unclassified",
		}},
	}
	mb, err := marshalManifest(man)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, shard
}

func TestScanCanonicalClean(t *testing.T) {
	root, _ := writeTestCorpus(t)
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() {
		t.Fatalf("expected clean scan: %+v", res)
	}
	if res.Files != 1 || res.Records != 1 || !res.ManifestDigestOK() ||
		res.ManifestSHA != res.Recomputed || res.ManifestCanonical != res.Recomputed {
		t.Fatalf("unexpected scan result: files=%d records=%d sha=%s canonical=%s recomputed=%s", res.Files, res.Records, res.ManifestSHA, res.ManifestCanonical, res.Recomputed)
	}
}

// TestScanCanonicalAcceptsCanonicalizedManifest models the on-disk manifest
// written by release tooling: it may carry installer metadata that the corpus
// importer does not model (accepted_previous) and may keep map keys in a
// different order. Those differences must not be reported as a digest mismatch
// when every corpus-level check agrees.
func TestScanCanonicalAcceptsCanonicalizedManifest(t *testing.T) {
	second := strings.Replace(sampleRecord, `"r1"`, `"r2"`, 1)
	second = strings.Replace(second, `"UNREVIEWED"`, `"CHANGE"`, 1)
	root, shard := writeTestCorpus(t, sampleRecord, second)
	dir := filepath.Join(root, "translations")
	body, err := os.ReadFile(shard)
	if err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{
  "schema_version": 1,
  "counts": {
    "files": 1,
    "records": 2,
    "jp": 2,
    "official_en": 2,
    "real_en": 0,
    "missing_jp": 0,
    "missing_official_en": 0,
    "by_type": {
      "unclassified": 2
    },
    "by_review_status": {
      "UNREVIEWED": 1,
      "CHANGE": 1
    }
  },
  "files": [
    {
      "path": "unclassified/Test.json",
      "sha256": %q,
      "records": 2,
      "type": "unclassified",
      "accepted_previous": [
        "0000000000000000000000000000000000000000000000000000000000000000"
      ]
    }
  ]
}
`, shaBytes(body))
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() || !res.ManifestDigestOK() {
		t.Fatalf("canonicalized manifest rejected: %+v", res)
	}
	if res.ManifestCanonical != res.Recomputed {
		t.Fatalf("canonical digests differ: %s != %s", res.ManifestCanonical, res.Recomputed)
	}
	if res.ManifestSHA == res.Recomputed {
		t.Fatal("fixture did not exercise a raw/canonical byte difference")
	}
	if scanIssues(res) != 0 {
		t.Fatalf("unexpected findings: issues=%d result=%+v", scanIssues(res), res)
	}
}

// TestScanCanonicalDetectsManifestDigestOnlyMismatch keeps every per-shard
// check passing but stores the manifest files in a different order. The
// canonical manifest still differs from the rebuilt manifest, so the scan must
// fail with exactly one finding and no fake success.
func TestScanCanonicalDetectsManifestDigestOnlyMismatch(t *testing.T) {
	root, _ := writeTestCorpus(t)
	dir := filepath.Join(root, "translations")
	secondBody := []byte(`{"schema_version":1,"records":[` + strings.Replace(sampleRecord, `"r1"`, `"r2"`, 1) + `]}` + "\n")
	if err := os.WriteFile(filepath.Join(dir, "unclassified", "Second.json"), secondBody, 0o644); err != nil {
		t.Fatal(err)
	}
	firstBody, err := os.ReadFile(filepath.Join(dir, "unclassified", "Test.json"))
	if err != nil {
		t.Fatal(err)
	}
	man := &importer.Manifest{
		SchemaVersion: 1,
		Counts: importer.ManifestCounts{
			Files: 2, Records: 2, JP: 2, OfficialEN: 2,
			ByType:         map[string]int{"unclassified": 2},
			ByReviewStatus: map[string]int{"UNREVIEWED": 2},
		},
		Files: []importer.ManifestFile{
			{Path: "unclassified/Test.json", SHA256: shaBytes(firstBody), Records: 1, Type: "unclassified"},
			{Path: "unclassified/Second.json", SHA256: shaBytes(secondBody), Records: 1, Type: "unclassified"},
		},
	}
	mb, err := marshalManifest(man)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.HashMismatchCount != 0 || res.CountMismatchCount != 0 || res.SchemaErrorCount != 0 ||
		res.DuplicateIDCount != 0 || res.ExtraCount != 0 || res.MissingCount != 0 {
		t.Fatalf("fixture has unrelated findings: %+v", res)
	}
	if res.ManifestDigestOK() || res.OK() {
		t.Fatalf("manifest digest mismatch not detected: %+v", res)
	}
	if res.ManifestMismatchCount() != 1 || scanIssues(res) != 1 {
		t.Fatalf("manifest mismatch counters: mismatch=%d issues=%d", res.ManifestMismatchCount(), scanIssues(res))
	}
}

// TestScanCanonicalDetectsStaleManifest ensures a manifest that no longer
// matches the shard bytes cannot produce a full PASS.
func TestScanCanonicalDetectsStaleManifest(t *testing.T) {
	root, shard := writeTestCorpus(t)
	stale := []byte(`{"schema_version":1,"records":[` + strings.Replace(sampleRecord, `"jp": "source"`, `"jp": "source changed"`, 1) + `]}` + "\n")

	if err := os.WriteFile(shard, stale, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.HashMismatchCount != 1 || res.ManifestDigestOK() || res.OK() {
		t.Fatalf("stale manifest not detected: %+v", res)
	}
}

func TestScanCanonicalDetectsHashMismatch(t *testing.T) {
	root, shard := writeTestCorpus(t)
	if err := os.WriteFile(shard, []byte(`{"schema_version":1,"records":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK() || res.HashMismatchCount != 1 {
		t.Fatalf("hash mismatch not detected: %+v", res)
	}
}

func TestScanCanonicalDetectsMissingAndExtra(t *testing.T) {
	root, shard := writeTestCorpus(t)
	if err := os.Remove(shard); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "translations", "extra.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.MissingCount != 1 || res.ExtraCount != 1 || res.OK() {
		t.Fatalf("missing/extra not detected: %+v", res)
	}
}

func TestScanCanonicalDetectsDuplicateIDs(t *testing.T) {
	root, _ := writeTestCorpus(t, sampleRecord)
	// Replace the manifest with two files that both contain r1.
	dir := filepath.Join(root, "translations")
	body := []byte(`{"schema_version":1,"records":[` + sampleRecord + `]}` + "\n")
	second := filepath.Join(dir, "unclassified", "Second.json")
	if err := os.WriteFile(second, body, 0o644); err != nil {
		t.Fatal(err)
	}
	man := &importer.Manifest{
		SchemaVersion: 1,
		Counts: importer.ManifestCounts{
			Files: 2, Records: 2, JP: 2, OfficialEN: 2,
			ByType:         map[string]int{"unclassified": 2},
			ByReviewStatus: map[string]int{"UNREVIEWED": 2},
		},
		Files: []importer.ManifestFile{
			{Path: "unclassified/Test.json", SHA256: shaBytes(body), Records: 1, Type: "unclassified"},
			{Path: "unclassified/Second.json", SHA256: shaBytes(body), Records: 1, Type: "unclassified"},
		},
	}
	mb, err := marshalManifest(man)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.DuplicateIDCount != 1 {
		t.Fatalf("duplicate id not detected: %+v", res)
	}
}

func TestScanCanonicalRejectsSymlinkedShard(t *testing.T) {
	root, shard := writeTestCorpus(t)
	target := filepath.Join(root, "outside.json")
	if err := os.WriteFile(target, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(shard); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, shard); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	res, err := scanCanonical(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.SymlinkCount != 1 || res.OK() {
		t.Fatalf("symlink was not rejected: %+v", res)
	}
}

func TestSafeManifestPath(t *testing.T) {
	for _, p := range []string{"a.json", "dir/a.json", "a/b/c.json"} {
		if !safeManifestPath(p) {
			t.Fatalf("%q should be safe", p)
		}
	}
	for _, p := range []string{"", "/a.json", "../a.json", "a/../b.json", `a\b.json`, "."} {
		if safeManifestPath(p) {
			t.Fatalf("%q should be rejected", p)
		}
	}
}
