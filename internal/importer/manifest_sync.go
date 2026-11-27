package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Manifest sync stages. A patch build reports each stage through
// PatchProgress so an interactive and a command-line caller see the same
// sequence: detect -> validate -> recompute -> atomic write -> revalidate.
const (
	ManifestSyncStageDetect     = "detect"
	ManifestSyncStageValidate   = "validate"
	ManifestSyncStageRecompute  = "recompute"
	ManifestSyncStageWrite      = "write"
	ManifestSyncStageRevalidate = "revalidate"
)

// ManifestSyncProgress is one observable step of a canonical manifest sync.
type ManifestSyncProgress struct {
	Stage  string
	Done   int
	Total  int
	Detail string
}

// ManifestSyncResult is the technical outcome of reconciling
// translations/manifest.json with the canonical shards on disk.
//
// It is deliberately separate from ValidationReport: this type records what
// the sync changed, while ValidationReport records the strict post-sync
// canonical validation.
type ManifestSyncResult struct {
	SchemaVersion  int               `json:"schema_version"`
	Status         string            `json:"status"`
	Changed        bool              `json:"changed"`
	ManifestPath   string            `json:"manifest_path"`
	PreviousSHA256 string            `json:"previous_sha256"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	Touched        []string          `json:"touched,omitempty"`
	Added          []string          `json:"added,omitempty"`
	Removed        []string          `json:"removed,omitempty"`
	Counts         ManifestCounts    `json:"counts"`
	Overrides      int               `json:"overrides_checked"`
	Checks         map[string]bool   `json:"checks"`
	Errors         []string          `json:"errors,omitempty"`
	Warnings       []string          `json:"warnings,omitempty"`
	Validation     *ValidationReport `json:"validation,omitempty"`
}

// SyncCanonicalManifest reconciles translations/manifest.json with the shard
// working tree before a patch build.
//
// Detection compares every manifest file entry's SHA-256, record count and
// shard inventory against the bytes on disk. Every shard whose bytes or record
// count changed is validated against the authenticated source corpus using the
// existing record, source and text-fidelity validators. The complete manifest
// (all shard hashes and the aggregate counts block) is then recomputed with the
// existing canonical serializer. The manifest is replaced atomically only when
// validation passed and the bytes actually changed. Finally the existing
// strict canonical validator runs again; if it fails, the previous manifest is
// restored and the sync fails closed.
//
// The No-Honorifics overlay is validated against the current canonical real_en
// before the manifest write. A stale, duplicate, unknown or inactive override
// is reported as an editorial-review blocker; base hashes are never rewritten.
func SyncCanonicalManifest(ctx context.Context, cfg Config, corp *Corpus, edition EnglishEdition, overlayPath string, progress func(ManifestSyncProgress)) (*ManifestSyncResult, error) {
	res := &ManifestSyncResult{
		SchemaVersion: 1,
		Status:        "FAIL",
		Checks:        map[string]bool{},
	}
	emit := func(stage, detail string) {
		if progress != nil {
			progress(ManifestSyncProgress{Stage: stage, Detail: detail})
		}
	}
	emitCount := func(stage, detail string, done, total int) {
		if progress != nil {
			progress(ManifestSyncProgress{Stage: stage, Detail: detail, Done: done, Total: total})
		}
	}
	fail := func(format string, args ...any) {
		res.Errors = append(res.Errors, fmt.Sprintf(format, args...))
	}
	if edition != EditionHonorifics && edition != EditionNoHonorifics {
		return nil, fmt.Errorf("unknown English edition %q", edition)
	}

	manPath := filepath.Join(cfg.TranslationsDir, "manifest.json")
	res.ManifestPath = manifestDisplayPath(cfg, manPath)

	oldBytes, err := os.ReadFile(manPath)
	if err != nil {
		return nil, fmt.Errorf("translations/manifest.json: %w", err)
	}
	res.PreviousSHA256 = shaBytes(oldBytes)
	var oldMan Manifest
	if err := json.Unmarshal(oldBytes, &oldMan); err != nil {
		return nil, fmt.Errorf("translations/manifest.json: %w", err)
	}
	if oldMan.SchemaVersion != 1 {
		return nil, fmt.Errorf("translations/manifest.json: unsupported schema_version %d", oldMan.SchemaVersion)
	}
	manifestByPath := make(map[string]ManifestFile, len(oldMan.Files))
	for _, f := range oldMan.Files {
		if !safePatchRel(f.Path) {
			return nil, fmt.Errorf("translations/manifest.json: unsafe shard path %q", f.Path)
		}
		if _, dup := manifestByPath[f.Path]; dup {
			return nil, fmt.Errorf("translations/manifest.json: duplicate shard path %q", f.Path)
		}
		if f.SHA256 == "" {
			return nil, fmt.Errorf("translations/manifest.json: shard %s has an empty sha256", f.Path)
		}
		manifestByPath[f.Path] = f
	}
	res.Checks["manifest_read"] = true

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	emit(ManifestSyncStageDetect, "comparing working-tree shards with translations/manifest.json")
	shards, err := readCanonicalShardBytes(cfg.TranslationsDir)
	if err != nil {
		return nil, fmt.Errorf("read canonical shards: %w", err)
	}
	res.Checks["shard_inventory"] = len(shards) == len(oldMan.Files)
	if len(shards) != len(oldMan.Files) {
		fail("shard count %d != manifest files %d", len(shards), len(oldMan.Files))
	}
	for rel := range manifestByPath {
		if _, ok := shards[rel]; !ok {
			res.Removed = append(res.Removed, rel)
		}
	}
	for rel := range shards {
		if _, ok := manifestByPath[rel]; !ok {
			res.Added = append(res.Added, rel)
		}
	}
	sort.Strings(res.Removed)
	sort.Strings(res.Added)
	for _, rel := range res.Removed {
		fail("shard %s is listed in the manifest but missing from translations/", rel)
	}
	for _, rel := range res.Added {
		fail("shard %s exists in translations/ but is not listed in the manifest", rel)
	}
	if len(res.Errors) > 0 {
		res.Status = "FAIL"
		return res, nil
	}
	for _, collision := range sameFileCaseCollisions(cfg.TranslationsDir, manifestByPath) {
		fail("shard identity collision: %s; resolve the shard layout before building", collision)
	}
	// Case-distinct paths are reported by the import/build path
	// (checkShardPathCollisions) and by the standalone candidate verifier. They
	// are deliberately NOT fatal here: the installed editorial corpus may still
	// carry a legacy case-distinct pair, and a patch build must keep working
	// until the corpus layout itself is migrated.
	if len(res.Errors) > 0 {
		res.Status = "FAIL"
		return res, nil
	}

	paths := make([]string, 0, len(shards))
	for rel := range shards {
		paths = append(paths, rel)
	}
	sort.Strings(paths)

	// Detect every shard whose working-tree bytes or record count differ from
	// the manifest entry. The manifest may be stale in either dimension.
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		b := shards[rel]
		mf := manifestByPath[rel]
		var sh Shard
		if err := json.Unmarshal(b, &sh); err != nil {
			fail("shard %s: invalid JSON: %v", rel, err)
			continue
		}
		if shaBytes(b) != mf.SHA256 || len(sh.Records) != mf.Records {
			res.Touched = append(res.Touched, rel)
		}
	}
	res.Checks["touched_detected"] = true
	if len(res.Errors) > 0 {
		res.Status = "FAIL"
		return res, nil
	}

	// Validate the whole shard inventory for global record-id uniqueness and,
	// when the sparse overlay is in use, retain the current record view for
	// overlay validation.
	needOverlay := edition == EditionNoHonorifics
	ids := make(map[string]string, oldMan.Counts.Records)
	byID := make(map[string]Record, oldMan.Counts.Records)
	idsUnique := true
	for _, rel := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var sh Shard
		if err := json.Unmarshal(shards[rel], &sh); err != nil {
			fail("shard %s: invalid JSON: %v", rel, err)
			continue
		}
		if sh.SchemaVersion != 1 {
			fail("shard %s: schema_version %d", rel, sh.SchemaVersion)
		}
		for _, r := range sh.Records {
			if r.RecordID == "" {
				fail("shard %s: empty record_id", rel)
				continue
			}
			if prev, ok := ids[r.RecordID]; ok {
				fail("duplicate record_id %s in %s and %s", r.RecordID, prev, rel)
				idsUnique = false
				continue
			}
			ids[r.RecordID] = rel
			if needOverlay {
				byID[r.RecordID] = r
			}
		}
	}
	res.Checks["record_ids_unique"] = idsUnique

	// Full validation of every touched shard against the authenticated source.
	emitCount(ManifestSyncStageValidate, "validating edited canonical shards", 0, len(res.Touched))
	for i, rel := range res.Touched {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		emitCount(ManifestSyncStageValidate, "validating "+rel, i, len(res.Touched))
		for _, e := range validateTouchedShard(corp, rel, shards[rel]) {
			fail("%s", e)
		}
	}
	if len(res.Touched) == 0 {
		res.Checks["touched_shards_validated"] = true
	} else {
		res.Checks["touched_shards_validated"] = len(res.Errors) == 0
	}

	// No-Honorifics overrides are validated against the current canonical
	// real_en before any manifest write. This is an editorial-review gate:
	// stale base hashes are reported, never rewritten.
	if needOverlay {
		path := overlayPath
		if path == "" {
			path = filepath.Join(cfg.TranslationsDir, "variants", "no-honorifics.json")
		}
		ov, err := LoadNoHonorificsOverlay(path)
		if err != nil {
			fail("no-honorifics overlay (editorial review blocker): %v", err)
		} else if err := ov.ValidateAgainstRecords(byID); err != nil {
			fail("no-honorifics overlay (editorial review blocker): %v", err)
		} else {
			res.Overrides = len(ov.Overrides)
			res.Checks["overlay_current"] = true
		}
	}

	if len(res.Errors) > 0 {
		res.Status = "FAIL"
		return res, nil
	}

	// Recompute every shard SHA-256 and the full aggregate counts block with
	// the same canonical serializer used by the importer.
	emit(ManifestSyncStageRecompute, "recomputing canonical shard hashes and aggregate counts")
	newMan, newBytes, err := BuildManifestFromShardsWithPrevious(shards, &oldMan)
	if err != nil {
		return nil, fmt.Errorf("recompute manifest: %w", err)
	}
	res.Counts = newMan.Counts
	res.ManifestSHA256 = shaBytes(newBytes)
	res.Checks["manifest_recomputed"] = true
	res.Changed = !bytes.Equal(oldBytes, newBytes)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if res.Changed {
		emit(ManifestSyncStageWrite, "atomically updating translations/manifest.json")
		if err := writeFileAtomic(manPath, newBytes, 0o644); err != nil {
			return nil, fmt.Errorf("atomic manifest write: %w", err)
		}
		res.Checks["atomic_manifest_write"] = true
	} else {
		emit(ManifestSyncStageWrite, "translations/manifest.json is already current")
		res.Checks["manifest_current"] = true
	}

	// Re-run the existing strict canonical validator after the sync. If it
	// cannot prove the tree, restore the previous manifest and fail closed.
	emit(ManifestSyncStageRevalidate, "re-running the strict canonical validator")
	val, verr := ValidateOutput(cfg, corp)
	if verr != nil {
		restoreErr := restoreManifestOnFailure(manPath, oldBytes, res.Changed)
		res.Errors = append(res.Errors, fmt.Sprintf("strict canonical validation after sync: %v", verr))
		if restoreErr != nil {
			res.Errors = append(res.Errors, restoreErr.Error())
		}
		res.Status = "FAIL"
		return res, nil
	}
	res.Validation = val
	if val.Status != "PASS" {
		restoreErr := restoreManifestOnFailure(manPath, oldBytes, res.Changed)
		msg := "strict canonical validation after sync failed"
		if len(val.Errors) > 0 {
			msg += ": " + strings.Join(firstErrors(val.Errors, 8), "; ")
		}
		res.Errors = append(res.Errors, msg)
		if restoreErr != nil {
			res.Errors = append(res.Errors, restoreErr.Error())
		}
		res.Status = "FAIL"
		return res, nil
	}
	res.Checks["strict_validation"] = true
	res.Checks["text_fidelity"] = val.Checks["text_fidelity"]
	res.Status = "PASS"
	return res, nil
}

// validateTouchedShard applies the existing schema, record-shape, source
// authentication and text-fidelity checks to every record of one edited shard.
func validateTouchedShard(corp *Corpus, rel string, raw []byte) []string {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}
	if err := validateShardKeys(raw); err != nil {
		add("shard %s: schema shape: %v", rel, err)
	}
	var sh Shard
	if err := json.Unmarshal(raw, &sh); err != nil {
		add("shard %s: invalid JSON: %v", rel, err)
		return errs
	}
	if sh.SchemaVersion != 1 {
		add("shard %s: schema_version %d", rel, sh.SchemaVersion)
	}
	for _, r := range sh.Records {
		label := r.RecordID
		if label == "" {
			label = "<empty record_id>"
		}
		if err := validateRecordShape(r); err != nil {
			add("%s %s: schema: %v", rel, label, err)
			continue
		}
		if err := validateManifestRecord(corp, r); err != nil {
			add("%s %s: %v", rel, label, err)
		}
	}
	return errs
}

// validateManifestRecord proves the immutable source identity of one edited
// record. It reuses the patch-side source authentication and text fidelity
// checks and additionally anchors the stored record_id to its deterministic
// source-derived form.
func validateManifestRecord(corp *Corpus, r Record) error {
	bank := findBank(corp, r.Source.Bank)
	if bank == nil {
		return fmt.Errorf("source bank %q not found in the authenticated corpus", r.Source.Bank)
	}
	if r.Source.Platform != "switch2" {
		return fmt.Errorf("source.platform %q is not the authenticated platform", r.Source.Platform)
	}
	if r.Context.SourceSequence != r.Source.EntryIndex {
		return fmt.Errorf("context.source_sequence %d does not match source.entry_index %d", r.Context.SourceSequence, r.Source.EntryIndex)
	}
	aliases, ok := expectedLabelAliasCount(bank, r.Source.Label, r.Source.EntryIndex)
	if !ok {
		return fmt.Errorf("source label %q at entry_index %d is not present in the authenticated bank", r.Source.Label, r.Source.EntryIndex)
	}
	if r.Context.LabelAliasCount != aliases {
		return fmt.Errorf("context.label_alias_count %d does not match authenticated alias count %d", r.Context.LabelAliasCount, aliases)
	}
	wantID := makeRecordID(bank.Name, r.Source.Label, r.Source.EntryIndex, aliases)
	if r.RecordID != wantID {
		return fmt.Errorf("record_id is not the stable source-derived id (expected %s)", wantID)
	}
	if (r.Text.JP == nil) != (r.Source.JPAsset == nil) || (r.Text.JP == nil) != (r.Source.JPSourceSHA256 == nil) {
		return fmt.Errorf("JP text and JP source metadata are inconsistent")
	}
	if (r.Text.OfficialEN == nil) != (r.Source.OfficialENAsset == nil) || (r.Text.OfficialEN == nil) != (r.Source.OfficialENSourceSHA256 == nil) {
		return fmt.Errorf("official_en text and source metadata are inconsistent")
	}
	if err := validatePatchRecord(r, bank); err != nil {
		return err
	}
	return nil
}

// expectedLabelAliasCount returns the alias count the record builder would have
// used for this label/index, derived from the authenticated bank labels.
func expectedLabelAliasCount(bank *Bank, label string, index int) (int, bool) {
	if bank == nil || index < 0 {
		return 0, false
	}
	aliases := 1
	found := false
	for _, side := range []*Side{bank.JP, bank.EN} {
		if side == nil || index >= len(side.Text) {
			continue
		}
		slot := uint32(index)
		if side.Labels[slot] != label {
			continue
		}
		found = true
		if n := side.AliasCount[slot]; n > aliases {
			aliases = n
		}
	}
	return aliases, found
}

// sameFileCaseCollisions reports manifest paths that differ only by case and
// resolve to the same file. On a case-insensitive filesystem such a pair
// silently overwrites or shadows one shard, so the sync fails closed and asks
// for an explicit layout decision instead of accepting record loss.
func sameFileCaseCollisions(root string, files map[string]ManifestFile) []string {
	groups := map[string][]string{}
	for rel := range files {
		key := strings.ToLower(rel)
		groups[key] = append(groups[key], rel)
	}
	var out []string
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		sort.Strings(group)
		for i := 0; i < len(group); i++ {
			ai, err := os.Stat(filepath.Join(root, filepath.FromSlash(group[i])))
			if err != nil {
				continue
			}
			for j := i + 1; j < len(group); j++ {
				aj, err := os.Stat(filepath.Join(root, filepath.FromSlash(group[j])))
				if err != nil {
					continue
				}
				if os.SameFile(ai, aj) {
					out = append(out, fmt.Sprintf("%s and %s resolve to the same file", group[i], group[j]))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// readCanonicalShardBytes returns every canonical shard byte slice keyed by its
// slash-separated path relative to the translations root. manifest.json and the
// variants overlay are excluded. Symlinks and non-regular files are rejected.
func readCanonicalShardBytes(root string) (map[string][]byte, error) {
	shards := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".json") || d.Name() == "manifest.json" {
			return nil
		}
		if strings.Contains(filepath.ToSlash(p), "/variants/") {
			return nil
		}
		info, statErr := os.Lstat(p)
		if statErr != nil {
			return statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("canonical shard is a symlink: %s", p)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("canonical shard is not a regular file: %s", p)
		}
		b, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		shards[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		return nil, err
	}
	return shards, nil
}

// writeFileAtomic writes data to a temporary file in the destination directory,
// flushes it, and renames it over path. The previous file is replaced only when
// the complete write succeeded, so a failure never leaves a partial manifest.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".fefw-manifest-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	remove := true
	defer func() {
		if remove {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	remove = false
	// Directory fsync is best effort; some filesystems do not support it.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// restoreManifestOnFailure puts the previous manifest back when a post-write
// strict validation fails. It only runs when the sync actually changed bytes.
func restoreManifestOnFailure(path string, oldBytes []byte, changed bool) error {
	if !changed {
		return nil
	}
	if err := writeFileAtomic(path, oldBytes, 0o644); err != nil {
		return fmt.Errorf("could not restore the previous translations/manifest.json: %w", err)
	}
	return nil
}

// manifestDisplayPath keeps technical reports project-relative where possible.
func manifestDisplayPath(cfg Config, p string) string {
	if cfg.ProjectRoot != "" {
		if rel, err := filepath.Rel(cfg.ProjectRoot, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(p)
}
