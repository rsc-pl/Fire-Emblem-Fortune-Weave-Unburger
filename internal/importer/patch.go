package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fefw/internal/msbt"
	"fefw/internal/zstd"
)

// Patch layout constants. The default is a LayeredFS-style mod directory that
// can be copied unchanged onto a loader's mod path. The Atmosphere layout is
// only usable when an authenticated 16-hex title id is available; it is never
// guessed from a filename or a program-id candidate.
const (
	PatchLayoutLayeredFS  = "layeredfs"
	PatchLayoutAtmosphere = "atmosphere"

	PatchManifestName   = "BUILD_MANIFEST.json"
	patchDistDir        = "dist"
	patchModHonorifics  = "FEFW-UNBURGER-Honorifics"
	patchModNoHonorific = "FEFW-UNBURGER-No-Honorifics"
	patchCacheVersion   = "fefw-msbt-bank-cache-v1"
	DefaultPatchVersion = "fefw-patch-v1"
)

// PatchOptions selects the inputs and output of a player-patch build.
//
// The build composes the installed canonical translation corpus against the
// staged original game sources and writes a LayeredFS-style mod tree and a
// ready-to-extract ZIP archive. It never edits translations, sources or the
// installer.
type PatchOptions struct {
	Config       Config
	Edition      EnglishEdition
	OutputDir    string
	OverlayPath  string
	BuildVersion string
	// Layout selects the mod-directory hierarchy. The empty value means the
	// default LayeredFS layout. PatchLayoutAtmosphere requires an authenticated
	// title id in the source inventory and otherwise fails without writing.
	Layout string
	// CacheDir holds validated, content-addressed bank rebuilds. It defaults
	// below Config.WorkDir and is never part of the published tree.
	CacheDir string
	// TargetVersion is recorded as metadata. It is not inferred from filenames
	// or hashes; when the game version is not authenticated the caller passes
	// "UNKNOWN".
	TargetVersion string
}

// PatchProgress is one observable stage of a patch build.
type PatchProgress struct {
	Stage  string
	Done   int
	Total  int
	Detail string
}

// PatchFile describes one rebuilt message bank in the output overlay.
type PatchFile struct {
	Path                   string `json:"path"`
	Bank                   string `json:"bank"`
	Records                int    `json:"records"`
	ChangedRecords         int    `json:"changed_records"`
	DecompressedSHA256     string `json:"decompressed_sha256"`
	CompressedSHA256       string `json:"compressed_sha256"`
	CompressedSize         int64  `json:"compressed_size"`
	DecompressedSize       int    `json:"decompressed_size"`
	SourceCompressedSHA256 string `json:"source_compressed_sha256"`
}

// PatchSource records the authenticated source identity used by a build.
type PatchSource struct {
	ManifestSHA256    string `json:"manifest_sha256"`
	ManifestFiles     int    `json:"manifest_files"`
	ManifestRecords   int    `json:"manifest_records"`
	OverlaySHA256     string `json:"overlay_sha256,omitempty"`
	OverlayOverrides  int    `json:"overlay_overrides,omitempty"`
	InventorySHA256   string `json:"inventory_sha256"`
	SourceFiles       int    `json:"source_files"`
	SourceBytes       int64  `json:"source_bytes"`
	ProgramID         string `json:"program_id_candidate,omitempty"`
	ProgramIDSource   string `json:"program_id_source,omitempty"`
	ProgramIDStatus   string `json:"program_id_status"`
	TitleID           string `json:"title_id"`
	Region            string `json:"region"`
	GameVersion       string `json:"game_version"`
	NPDMStatus        string `json:"npdm_status"`
	TranslationFormat string `json:"translation_format"`
}

// PatchComposition is the deterministic record census of one edition.
type PatchComposition struct {
	Banks        int `json:"banks"`
	ChangedBanks int `json:"changed_banks"`
	Records      int `json:"records"`
	Emitted      int `json:"emitted"`
	Changed      int `json:"changed_records"`
	Unchanged    int `json:"unchanged_records"`
	NotEmitted   int `json:"not_emitted_records"`
	Fallbacks    int `json:"safety_fallbacks"`
	Overrides    int `json:"no_honorifics_overrides"`
	Empty        int `json:"emitted_empty"`
}

// PatchPackage describes the ready-to-extract archive beside the mod tree.
type PatchPackage struct {
	Format  string `json:"format"`
	Name    string `json:"name,omitempty"`
	Path    string `json:"path,omitempty"`
	Root    string `json:"root,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Entries int    `json:"entries"`
}

// PatchValidation records distinct delivery levels. Loader and in-game
// confirmation are explicit strings because neither was tested here.
type PatchValidation struct {
	AssetsGenerated   bool   `json:"assets_generated"`
	BinariesValidated bool   `json:"binaries_validated"`
	PackageAssembled  bool   `json:"package_assembled"`
	LoaderConfirmed   string `json:"loader_confirmed"`
	InGameConfirmed   string `json:"in_game_confirmed"`
	Runtime           string `json:"runtime"`
}

// PatchManifest is the deterministic build manifest written inside the output
// directory. It contains no timestamps and no machine-specific paths.
type PatchManifest struct {
	SchemaVersion        int              `json:"schema_version"`
	Kind                 string           `json:"kind"`
	Label                string           `json:"label"`
	ReleaseReady         bool             `json:"release_ready"`
	Edition              EnglishEdition   `json:"edition"`
	BuildVersion         string           `json:"build_version"`
	BuildID              string           `json:"build_id"`
	TargetVersion        string           `json:"target_version"`
	Layout               string           `json:"layout"`
	ModRoot              string           `json:"mod_root"`
	Source               PatchSource      `json:"source"`
	Composition          PatchComposition `json:"composition"`
	Files                []PatchFile      `json:"files"`
	Package              *PatchPackage    `json:"package,omitempty"`
	Validation           PatchValidation  `json:"validation"`
	TotalCompressedBytes int64            `json:"total_compressed_bytes"`
	TotalDecompressed    int64            `json:"total_decompressed_bytes"`
	Warnings             []string         `json:"warnings,omitempty"`
}

// PatchResult is the complete in-memory outcome of a patch build.
type PatchResult struct {
	SchemaVersion int            `json:"schema_version"`
	Status        string         `json:"status"`
	Edition       EnglishEdition `json:"edition"`
	OutputDir     string         `json:"output_dir"`
	ManifestPath  string         `json:"manifest_path"`
	ManifestSHA   string         `json:"manifest_sha256,omitempty"`

	Banks          int   `json:"banks"`
	ChangedBanks   int   `json:"changed_banks"`
	Records        int   `json:"records"`
	Emitted        int   `json:"emitted"`
	Changed        int   `json:"changed_records"`
	Unchanged      int   `json:"unchanged_records"`
	NotEmitted     int   `json:"not_emitted_records"`
	Fallbacks      int   `json:"safety_fallbacks"`
	Overrides      int   `json:"no_honorifics_overrides"`
	Empty          int   `json:"emitted_empty"`
	Files          int   `json:"files"`
	ReusedFiles    int   `json:"reused_files"`
	StaleRemoved   int   `json:"stale_files_removed"`
	CacheHits      int   `json:"cache_hits"`
	CacheMisses    int   `json:"cache_misses"`
	CompressedSize int64 `json:"compressed_bytes"`
	DecompressSize int64 `json:"decompressed_bytes"`

	Layout     string `json:"layout"`
	ModRoot    string `json:"mod_root"`
	ZipName    string `json:"zip_name,omitempty"`
	ZipPath    string `json:"zip_path,omitempty"`
	ZipSHA     string `json:"zip_sha256,omitempty"`
	ZipSize    int64  `json:"zip_size,omitempty"`
	ZipEntries int    `json:"zip_entries,omitempty"`
	ZipReused  bool   `json:"zip_reused,omitempty"`

	Validation PatchValidation `json:"validation"`

	Checks   map[string]bool `json:"checks"`
	Warnings []string        `json:"warnings,omitempty"`
	Errors   []string        `json:"errors,omitempty"`

	Started  time.Time `json:"-"`
	Finished time.Time `json:"-"`
}

// Elapsed returns the wall-clock build duration.
func (r *PatchResult) Elapsed() time.Duration {
	if r == nil || r.Finished.IsZero() {
		return 0
	}
	return r.Finished.Sub(r.Started)
}

// OK reports whether the build passed all checks.
func (r *PatchResult) OK() bool { return r != nil && r.Status == "PASS" }

// PatchPreflightReport is the cheap, non-destructive summary shown before a
// build starts. Full source hashing and text validation happen in BuildPatch.
type PatchPreflightReport struct {
	Edition          EnglishEdition `json:"edition"`
	OutputDir        string         `json:"output_dir"`
	OutputExists     bool           `json:"output_exists"`
	OutputOwned      bool           `json:"output_owned"`
	OutputFiles      int            `json:"output_files"`
	SourcesStaged    bool           `json:"sources_staged"`
	SourceError      string         `json:"source_error,omitempty"`
	LedgerPresent    bool           `json:"ledger_present"`
	ManifestFiles    int            `json:"manifest_files"`
	ManifestRecords  int            `json:"manifest_records"`
	ManifestRealEN   int            `json:"manifest_real_en"`
	OverlayPresent   bool           `json:"overlay_present"`
	OverlayOverrides int            `json:"overlay_overrides"`
	TargetVersion    string         `json:"target_version"`
	ProgramID        string         `json:"program_id_candidate,omitempty"`
	ProgramIDStatus  string         `json:"program_id_status"`
	Layout           string         `json:"layout"`
	ModRoot          string         `json:"mod_root"`
	ZipName          string         `json:"zip_name,omitempty"`
	ZipPath          string         `json:"zip_path,omitempty"`
	ZipExists        bool           `json:"zip_exists"`
	TitleID          string         `json:"title_id"`
	TitleIDStatus    string         `json:"title_id_status"`
	Warnings         []string       `json:"warnings,omitempty"`
	Errors           []string       `json:"errors,omitempty"`
}

// HasBlockingError reports whether the cheap preflight already proves the build
// cannot succeed. A missing ledger, unstaged source, unowned output directory
// or an invalid overlay must be resolved before any file is written.
func (p *PatchPreflightReport) HasBlockingError() bool {
	if p == nil {
		return true
	}
	if len(p.Errors) > 0 || !p.SourcesStaged || !p.LedgerPresent || !p.OutputOwned {
		return true
	}
	if p.Edition == EditionNoHonorifics && !p.OverlayPresent {
		return true
	}
	return false
}

// DefaultPatchOutputDir returns the project-relative default output directory
// for one edition. It is always outside translations and the staged source.
func DefaultPatchOutputDir(cfg Config, edition EnglishEdition) string {
	return filepath.ToSlash(filepath.Join(".local", "work", "patch-build", string(edition)))
}

// PatchModDir returns the stable, human-readable LayeredFS mod directory name
// for one edition.
func PatchModDir(edition EnglishEdition) string {
	if edition == EditionNoHonorifics {
		return patchModNoHonorific
	}
	return patchModHonorifics
}

// PatchModRoot returns the relative root that contains romfs/ for the selected
// layout. The Atmosphere layout requires a real authenticated title id; an
// unknown or malformed id is rejected instead of being invented.
func PatchModRoot(edition EnglishEdition, layout, titleID string) (string, error) {
	switch layout {
	case "", PatchLayoutLayeredFS:
		return PatchModDir(edition), nil
	case PatchLayoutAtmosphere:
		id := strings.TrimSpace(titleID)
		if len(id) != 16 {
			return "", fmt.Errorf("atmosphere layout requires an authenticated 16-hex title id; got %q", titleID)
		}
		for _, r := range id {
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
				return "", fmt.Errorf("atmosphere layout title id is not hexadecimal: %q", titleID)
			}
		}
		return path.Join("atmosphere", "contents", strings.ToLower(id)), nil
	default:
		return "", fmt.Errorf("unknown patch layout %q", layout)
	}
}

// PatchArchiveName returns the stable, human-readable ZIP name for one edition.
func PatchArchiveName(edition EnglishEdition, buildVersion string) string {
	return PatchModDir(edition) + "-" + sanitizePatchVersion(buildVersion) + ".zip"
}

func sanitizePatchVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultPatchVersion
	}
	var b strings.Builder
	lastDash := false
	for _, r := range v {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if ok {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "._-")
	if out == "" {
		return DefaultPatchVersion
	}
	return out
}

// DefaultPatchCacheDir returns the per-edition validated rebuild cache.
func DefaultPatchCacheDir(cfg Config, edition EnglishEdition) string {
	return filepath.Join(cfg.WorkDir, "patch-cache", string(edition))
}

type normalizedPatchOptions struct {
	PatchOptions
	projectRoot string
	outputAbs   string
	outputDisp  string
	overlayAbs  string
	cacheAbs    string
	cacheDisp   string
}

func normalizePatchOptions(opt PatchOptions) (*normalizedPatchOptions, error) {
	if opt.Edition != EditionHonorifics && opt.Edition != EditionNoHonorifics {
		return nil, fmt.Errorf("unknown English edition %q", opt.Edition)
	}
	if opt.Layout == "" {
		opt.Layout = PatchLayoutLayeredFS
	}
	if opt.Layout != PatchLayoutLayeredFS && opt.Layout != PatchLayoutAtmosphere {
		return nil, fmt.Errorf("unknown patch layout %q", opt.Layout)
	}
	cfg := opt.Config
	if cfg.ProjectRoot == "" {
		cfg.ProjectRoot = "."
	}
	root, err := filepath.Abs(cfg.ProjectRoot)
	if err != nil {
		return nil, fmt.Errorf("project root: %w", err)
	}
	anchor := func(p, fallback string) string {
		if p == "" {
			p = fallback
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		return filepath.Clean(p)
	}
	cfg.ProjectRoot = root
	cfg.SourceRoot = anchor(cfg.SourceRoot, filepath.Join(".local", "_incoming", "fefw-original-sources"))
	cfg.TranslationsDir = anchor(cfg.TranslationsDir, "translations")
	cfg.EvidenceDir = anchor(cfg.EvidenceDir, filepath.Join(".local", "technical", "evidence"))
	cfg.ReportsDir = anchor(cfg.ReportsDir, filepath.Join(".local", "reports"))
	cfg.WorkDir = anchor(cfg.WorkDir, filepath.Join(".local", "work"))
	opt.Config = cfg

	out := opt.OutputDir
	if out == "" {
		out = filepath.Join(cfg.WorkDir, "patch-build", string(opt.Edition))
	} else if !filepath.IsAbs(out) {
		out = filepath.Join(root, out)
	}
	out, err = filepath.Abs(out)
	if err != nil {
		return nil, fmt.Errorf("output directory: %w", err)
	}
	out = filepath.Clean(out)
	if err := checkPatchOutputLocation(root, cfg, out); err != nil {
		return nil, err
	}
	disp := out
	if rel, relErr := filepath.Rel(root, out); relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		disp = filepath.ToSlash(rel)
	}

	overlay := opt.OverlayPath
	if opt.Edition == EditionNoHonorifics {
		if overlay == "" {
			overlay = filepath.Join(cfg.TranslationsDir, "variants", "no-honorifics.json")
		} else if !filepath.IsAbs(overlay) {
			overlay = filepath.Join(root, overlay)
		}
		overlay = filepath.Clean(overlay)
	}
	if opt.BuildVersion == "" {
		opt.BuildVersion = DefaultPatchVersion
	}
	if opt.TargetVersion == "" {
		opt.TargetVersion = "UNKNOWN"
	}

	cache := opt.CacheDir
	if cache == "" {
		cache = DefaultPatchCacheDir(cfg, opt.Edition)
	} else if !filepath.IsAbs(cache) {
		cache = filepath.Join(root, cache)
	}
	cache, err = filepath.Abs(cache)
	if err != nil {
		return nil, fmt.Errorf("cache directory: %w", err)
	}
	cache = filepath.Clean(cache)
	if err := checkPatchCacheLocation(root, cfg, cache); err != nil {
		return nil, err
	}
	cacheDisp := cache
	if rel, relErr := filepath.Rel(root, cache); relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		cacheDisp = filepath.ToSlash(rel)
	}
	return &normalizedPatchOptions{
		PatchOptions: opt,
		projectRoot:  root,
		outputAbs:    out,
		outputDisp:   disp,
		overlayAbs:   overlay,
		cacheAbs:     cache,
		cacheDisp:    cacheDisp,
	}, nil
}

func checkPatchOutputLocation(root string, cfg Config, out string) error {
	inside := func(base, target string) bool {
		baseAbs, err1 := filepath.Abs(base)
		targetAbs, err2 := filepath.Abs(target)
		if err1 != nil || err2 != nil {
			return false
		}
		rel, err := filepath.Rel(baseAbs, targetAbs)
		if err != nil {
			return false
		}
		return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
	}
	if out == root {
		return fmt.Errorf("output directory must not be the project root")
	}
	if inside(out, root) {
		return fmt.Errorf("output directory must not contain the project root")
	}
	for label, base := range map[string]string{
		"translations":  cfg.TranslationsDir,
		"staged source": cfg.SourceRoot,
		"project .git":  filepath.Join(root, ".git"),
	} {
		if base == "" {
			continue
		}
		if inside(base, out) {
			return fmt.Errorf("output directory must not be inside %s", label)
		}
	}
	return nil
}

func checkPatchCacheLocation(root string, cfg Config, cache string) error {
	inside := func(base, target string) bool {
		baseAbs, err1 := filepath.Abs(base)
		targetAbs, err2 := filepath.Abs(target)
		if err1 != nil || err2 != nil {
			return false
		}
		rel, err := filepath.Rel(baseAbs, targetAbs)
		if err != nil {
			return false
		}
		return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
	}
	if cache == root {
		return fmt.Errorf("patch cache must not be the project root")
	}
	for label, base := range map[string]string{
		"translations":  cfg.TranslationsDir,
		"staged source": cfg.SourceRoot,
		"project .git":  filepath.Join(root, ".git"),
	} {
		if base == "" {
			continue
		}
		if inside(base, cache) {
			return fmt.Errorf("patch cache must not be inside %s", label)
		}
	}
	return nil
}

type patchOutputState struct {
	exists      bool
	owned       map[string]bool
	files       int
	manifest    *PatchManifest
	manifestRaw []byte
}

func inspectPatchOutput(out string) (*patchOutputState, error) {
	st := &patchOutputState{owned: map[string]bool{}}
	info, err := os.Lstat(out)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("output directory is a symlink")
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("output path is not a directory")
	}
	st.exists = true

	var all []string
	walkErr := filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(out, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("output contains a symlink: %s", rel)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("output contains a non-regular file: %s", rel)
		}
		all = append(all, rel)
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Strings(all)
	st.files = len(all)
	if len(all) == 0 {
		return st, nil
	}

	manifestPath := filepath.Join(out, PatchManifestName)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("output directory is not empty and has no %s; refusing to overwrite unrelated files", PatchManifestName)
	}
	var man PatchManifest
	if err := json.Unmarshal(raw, &man); err != nil {
		return nil, fmt.Errorf("existing %s is invalid: %w", PatchManifestName, err)
	}
	if man.SchemaVersion != 1 || man.Kind != "fefw-patch" {
		return nil, fmt.Errorf("existing %s is not a FEFW patch manifest", PatchManifestName)
	}
	st.manifest = &man
	st.manifestRaw = raw
	st.owned[PatchManifestName] = true
	for _, f := range man.Files {
		if !safePatchRel(f.Path) {
			return nil, fmt.Errorf("existing manifest contains an unsafe path: %q", f.Path)
		}
		st.owned[f.Path] = true
	}
	if man.Package != nil && man.Package.Path != "" {
		if !safePatchRel(man.Package.Path) || !strings.HasPrefix(man.Package.Path, patchDistDir+"/") {
			return nil, fmt.Errorf("existing manifest contains an unsafe package path: %q", man.Package.Path)
		}
		st.owned[man.Package.Path] = true
	}
	for _, rel := range all {
		if !st.owned[rel] {
			return nil, fmt.Errorf("output directory contains a file not owned by the previous patch build: %s", rel)
		}
	}
	return st, nil
}

func safePatchRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

// PatchPreflight performs the cheap, non-destructive checks that do not
// require loading the game corpus.
func PatchPreflight(opt PatchOptions) (*PatchPreflightReport, error) {
	n, err := normalizePatchOptions(opt)
	if err != nil {
		return nil, err
	}
	rep := &PatchPreflightReport{
		Edition:         n.Edition,
		OutputDir:       n.outputDisp,
		TargetVersion:   n.TargetVersion,
		ProgramIDStatus: "UNKNOWN",
		Layout:          n.Layout,
		TitleID:         "UNKNOWN",
		TitleIDStatus:   "UNKNOWN",
	}
	rep.ZipName = PatchArchiveName(n.Edition, n.BuildVersion)
	rep.ZipPath = path.Join(n.outputDisp, patchDistDir, rep.ZipName)
	if _, err := os.Stat(filepath.Join(n.outputAbs, patchDistDir, rep.ZipName)); err == nil {
		rep.ZipExists = true
	}
	st, err := inspectPatchOutput(n.outputAbs)
	if err != nil {
		return nil, err
	}
	rep.OutputExists = st.exists
	rep.OutputFiles = st.files
	rep.OutputOwned = !st.exists || st.files == 0 || st.manifest != nil

	jp, en := filepath.Join(n.Config.SourceRoot, "romfs", "Msg", "JPja"), filepath.Join(n.Config.SourceRoot, "romfs", "Msg", "USen")
	if _, err := os.Stat(jp); err != nil {
		rep.SourceError = "private JPja message source is not staged"
	} else if _, err := os.Stat(en); err != nil {
		rep.SourceError = "private USen message source is not staged"
	} else {
		rep.SourcesStaged = true
	}
	ledgerPath := filepath.Join(n.Config.EvidenceDir, "SOURCE_HASH_LEDGER.json")
	if _, err := os.Stat(ledgerPath); err == nil {
		rep.LedgerPresent = true
		if led, err := LoadLedger(n.Config); err == nil {
			rep.ProgramID = led.SourceIdentity.ProgramID
			rep.ProgramIDStatus = led.SourceIdentity.NPDMStatus
			if led.SourceIdentity.TitleID != "" {
				rep.TitleID = led.SourceIdentity.TitleID
			}
		}
	} else {
		rep.Warnings = append(rep.Warnings, "source hash ledger is missing; a full build will refuse the unverified source")
	}
	if rep.TitleID != "" && rep.TitleID != "UNKNOWN" {
		rep.TitleIDStatus = "AUTHENTICATED"
	} else {
		rep.TitleID = "UNKNOWN"
	}
	if modRoot, err := PatchModRoot(n.Edition, n.Layout, rep.TitleID); err == nil {
		rep.ModRoot = modRoot
	} else {
		rep.Errors = append(rep.Errors, err.Error())
	}

	manPath := filepath.Join(n.Config.TranslationsDir, "manifest.json")
	if raw, err := os.ReadFile(manPath); err == nil {
		var man Manifest
		if err := json.Unmarshal(raw, &man); err == nil {
			rep.ManifestFiles = man.Counts.Files
			rep.ManifestRecords = man.Counts.Records
			rep.ManifestRealEN = man.Counts.RealEN
		} else {
			rep.Errors = append(rep.Errors, "translations/manifest.json: "+err.Error())
		}
	} else {
		rep.Errors = append(rep.Errors, "translations/manifest.json: "+err.Error())
	}

	if n.Edition == EditionNoHonorifics {
		overlay, err := LoadNoHonorificsOverlay(n.overlayAbs)
		if err != nil {
			rep.Errors = append(rep.Errors, "no-honorifics overlay: "+err.Error())
		} else {
			rep.OverlayPresent = true
			rep.OverlayOverrides = len(overlay.Overrides)
		}
	}
	return rep, nil
}

type patchPlan struct {
	normalized *normalizedPatchOptions
	manifest   *Manifest
	manRawSHA  string
	layout     string
	modRoot    string
	records    []Record
	bankByName map[string]*Bank
	byBank     map[string][]Record
	overlay    map[string]NoHonorificsOverride
	overlaySHA string
	inventory  *InventoryReport
	invSHA     string

	composition PatchComposition
	replace     map[string]map[int][]byte
	changedFile map[string]int

	warnings []string
}

type builtBank struct {
	file     PatchFile
	readme   string
	encoded  []byte
	compress []byte
	cacheHit bool
}

// BuildPatch loads and validates the installed corpus and the staged original
// game sources, composes the selected edition, rebuilds only the banks whose
// effective text actually changed, and publishes an atomic RomFS overlay.
//
// Cancellation is cooperative and is checked before any output write. Once
// publication starts, each file is replaced atomically and BUILD_MANIFEST.json
// is written last.
func BuildPatch(ctx context.Context, opt PatchOptions, progress func(PatchProgress)) (*PatchResult, error) {
	started := time.Now()
	n, err := normalizePatchOptions(opt)
	if err != nil {
		return nil, err
	}
	res := &PatchResult{
		SchemaVersion: 1,
		Edition:       n.Edition,
		OutputDir:     n.outputDisp,
		Status:        "FAIL",
		Layout:        n.Layout,
		Validation: PatchValidation{
			LoaderConfirmed: "UNKNOWN_NOT_TESTED",
			InGameConfirmed: "UNKNOWN_NOT_TESTED",
			Runtime:         "UNKNOWN_NOT_TESTED",
		},
		Checks:  map[string]bool{},
		Started: started,
	}
	emit := func(p PatchProgress) {
		if progress != nil {
			progress(p)
		}
	}
	fail := func(format string, args ...any) *PatchResult {
		res.Errors = append(res.Errors, fmt.Sprintf(format, args...))
		res.Status = "FAIL"
		res.Finished = time.Now()
		return res
	}
	checkCtx := func() bool {
		if err := ctx.Err(); err != nil {
			return false
		}
		return true
	}

	emit(PatchProgress{Stage: "preflight", Detail: "checking output directory ownership"})
	st, err := inspectPatchOutput(n.outputAbs)
	if err != nil {
		return fail("preflight: %v", err), nil
	}
	res.Checks["output_ownership"] = true
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	emit(PatchProgress{Stage: "preflight", Detail: "verifying staged source inventory and ledger"})
	inv, err := Inventory(n.Config)
	if err != nil {
		return fail("source inventory: %v", err), nil
	}
	led, err := LoadLedger(n.Config)
	if err != nil {
		return fail("source ledger: %v (refusing unverified source)", err), nil
	}
	if err := VerifyLedger(inv, led); err != nil {
		return fail("source ledger: %v", err), nil
	}
	res.Checks["source_ledger"] = true
	if !checkCtx() {
		return nil, ctx.Err()
	}

	modRoot, err := PatchModRoot(n.Edition, n.Layout, inv.Identity.TitleID)
	if err != nil {
		return fail("layout: %v", err), nil
	}
	res.ModRoot = modRoot

	emit(PatchProgress{Stage: "preflight", Detail: "loading and authenticating message banks"})
	corp, err := LoadCorpus(n.Config)
	if err != nil {
		return fail("load corpus: %v", err), nil
	}
	if len(corp.Banks) == 0 {
		return fail("load corpus: no message banks were found"), nil
	}
	manPath := filepath.Join(n.Config.TranslationsDir, "manifest.json")
	manRaw, err := os.ReadFile(manPath)
	if err != nil {
		return fail("translations/manifest.json: %v", err), nil
	}
	var man Manifest
	if err := json.Unmarshal(manRaw, &man); err != nil {
		return fail("translations/manifest.json: %v", err), nil
	}
	if man.SchemaVersion != 1 {
		return fail("translations/manifest.json: unsupported schema_version %d", man.SchemaVersion), nil
	}
	res.Checks["manifest_schema"] = true
	if !checkCtx() {
		return nil, ctx.Err()
	}

	emit(PatchProgress{Stage: "preflight", Detail: "validating canonical shard hashes and text fidelity"})
	val, err := ValidateOutput(n.Config, corp)
	if err != nil {
		return fail("validate canonical corpus: %v", err), nil
	}
	if val.Status != "PASS" {
		msg := "canonical corpus validation failed"
		if len(val.Errors) > 0 {
			msg += ": " + strings.Join(firstErrors(val.Errors, 5), "; ")
		}
		return fail("%s", msg), nil
	}
	res.Checks["canonical_validation"] = true
	res.Checks["text_fidelity"] = val.Checks["text_fidelity"]
	if !checkCtx() {
		return nil, ctx.Err()
	}

	plan := &patchPlan{
		normalized:  n,
		manifest:    &man,
		manRawSHA:   shaBytes(manRaw),
		layout:      n.Layout,
		modRoot:     modRoot,
		inventory:   inv,
		invSHA:      inventoryDigest(inv),
		replace:     map[string]map[int][]byte{},
		changedFile: map[string]int{},
	}
	plan.bankByName = map[string]*Bank{}
	for i := range corp.Banks {
		b := &corp.Banks[i]
		plan.bankByName[b.Name] = b
	}
	nBanks := len(corp.Banks)

	emit(PatchProgress{Stage: "records", Detail: "loading canonical shards"})
	records, byBank, err := loadPatchRecords(n.Config, &man)
	if err != nil {
		return fail("load canonical shards: %v", err), nil
	}
	plan.records = records
	plan.byBank = byBank
	res.Banks = nBanks
	res.Records = len(records)
	if !checkCtx() {
		return nil, ctx.Err()
	}

	if n.Edition == EditionNoHonorifics {
		emit(PatchProgress{Stage: "records", Detail: "validating no-honorifics overlay"})
		ov, err := LoadNoHonorificsOverlay(n.overlayAbs)
		if err != nil {
			return fail("no-honorifics overlay: %v", err), nil
		}
		byID := map[string]Record{}
		for _, r := range records {
			byID[r.RecordID] = r
		}
		if err := ov.ValidateAgainstRecords(byID); err != nil {
			return fail("no-honorifics overlay: %v", err), nil
		}
		idx, err := ov.Index()
		if err != nil {
			return fail("no-honorifics overlay: %v", err), nil
		}
		plan.overlay = idx
		if b, err := os.ReadFile(n.overlayAbs); err == nil {
			plan.overlaySHA = shaBytes(b)
		}
	}
	res.Checks["overlay_validation"] = true

	emit(PatchProgress{Stage: "records", Detail: "resolving records to authenticated physical slots", Done: 0, Total: len(records)})
	comp, err := composePatchPlan(plan, func(done, total int, detail string) {
		emit(PatchProgress{Stage: "records", Done: done, Total: total, Detail: detail})
	})
	if err != nil {
		return fail("compose: %v", err), nil
	}
	plan.composition = comp
	res.Records = comp.Records
	res.Emitted = comp.Emitted
	res.Changed = comp.Changed
	res.Unchanged = comp.Unchanged
	res.NotEmitted = comp.NotEmitted
	res.Fallbacks = comp.Fallbacks
	res.Overrides = comp.Overrides
	res.Empty = comp.Empty
	res.ChangedBanks = comp.ChangedBanks
	res.Warnings = append(res.Warnings, plan.warnings...)
	res.Checks["record_mapping"] = true
	res.Validation.AssetsGenerated = true
	if !checkCtx() {
		return nil, ctx.Err()
	}

	emit(PatchProgress{Stage: "rebuild", Detail: "rebuilding changed banks", Done: 0, Total: len(plan.replace)})
	built, err := rebuildPatchBanks(plan, func(done, total int, detail string) {
		emit(PatchProgress{Stage: "rebuild", Done: done, Total: total, Detail: detail})
	})
	if err != nil {
		return fail("rebuild: %v", err), nil
	}
	res.Checks["bank_rebuild"] = true
	res.Checks["compression_roundtrip"] = true
	res.Checks["non_text_sections_preserved"] = true
	res.Validation.BinariesValidated = true
	for _, b := range built {
		if b.cacheHit {
			res.CacheHits++
		} else {
			res.CacheMisses++
		}
	}
	if !checkCtx() {
		return nil, ctx.Err()
	}

	files := make([]PatchFile, 0, len(built))
	paths := make([]string, 0, len(built))
	for p := range built {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		files = append(files, built[p].file)
		res.CompressedSize += built[p].file.CompressedSize
		res.DecompressSize += int64(built[p].file.DecompressedSize)
	}
	res.Files = len(files)
	if res.Files == 0 {
		res.Warnings = append(res.Warnings, "no effective text changes; the patch contains no bank overlays")
	}
	res.Warnings = sortedUnique(res.Warnings)

	var pkg *PatchPackage
	var zipBytes []byte
	if len(built) > 0 {
		emit(PatchProgress{Stage: "package", Detail: "assembling the edition ZIP archive"})
		zipName := PatchArchiveName(n.Edition, n.BuildVersion)
		zipRel := path.Join(patchDistDir, zipName)
		zipBytes, err = buildPatchArchive(modRoot, built)
		if err != nil {
			return fail("package: %v", err), nil
		}
		if err := verifyPatchArchive(zipBytes, modRoot, built); err != nil {
			return fail("package verification: %v", err), nil
		}
		pkg = &PatchPackage{
			Format:  "zip",
			Name:    zipName,
			Path:    zipRel,
			Root:    modRoot,
			SHA256:  shaBytes(zipBytes),
			Size:    int64(len(zipBytes)),
			Entries: len(built),
		}
		res.ZipName = zipName
		res.ZipPath = path.Join(n.outputDisp, filepath.ToSlash(zipRel))
		res.ZipSHA = pkg.SHA256
		res.ZipSize = pkg.Size
		res.ZipEntries = pkg.Entries
		res.Validation.PackageAssembled = true
		res.Checks["package_verification"] = true
	}
	res.Validation.LoaderConfirmed = "UNKNOWN_NOT_TESTED"
	res.Validation.InGameConfirmed = "UNKNOWN_NOT_TESTED"
	res.Validation.Runtime = "UNKNOWN_NOT_TESTED"
	if !checkCtx() {
		return nil, ctx.Err()
	}

	manifest := &PatchManifest{
		SchemaVersion: 1,
		Kind:          "fefw-patch",
		Label:         "TEST / INCOMPLETE",
		ReleaseReady:  false,
		Edition:       n.Edition,
		BuildVersion:  n.BuildVersion,
		TargetVersion: n.TargetVersion,
		Layout:        n.Layout,
		ModRoot:       modRoot,
		Source: PatchSource{
			ManifestSHA256:    plan.manRawSHA,
			ManifestFiles:     man.Counts.Files,
			ManifestRecords:   man.Counts.Records,
			OverlaySHA256:     plan.overlaySHA,
			OverlayOverrides:  len(plan.overlay),
			InventorySHA256:   plan.invSHA,
			SourceFiles:       inv.FileCount,
			SourceBytes:       inv.TotalBytes,
			ProgramID:         inv.Identity.ProgramID,
			ProgramIDSource:   inv.Identity.ProgramSource,
			ProgramIDStatus:   "UNKNOWN",
			TitleID:           "UNKNOWN",
			Region:            "UNKNOWN",
			GameVersion:       "UNKNOWN",
			NPDMStatus:        inv.Identity.NPDMStatus,
			TranslationFormat: "fefw-shards-v1",
		},
		Composition:          comp,
		Files:                files,
		Package:              pkg,
		Validation:           res.Validation,
		TotalCompressedBytes: res.CompressedSize,
		TotalDecompressed:    res.DecompressSize,
		Warnings:             sortedUnique(plan.warnings),
	}
	if inv.Identity.ProgramID != "" {
		manifest.Source.ProgramIDStatus = "NPDM_PROGRAM_ID_CANDIDATE"
	}
	if inv.Identity.TitleID != "" && inv.Identity.TitleID != "UNKNOWN" {
		manifest.Source.TitleID = inv.Identity.TitleID
	}
	manifest.BuildID = patchBuildID(manifest)
	manBytes, err := marshalDeterministic(manifest)
	if err != nil {
		return fail("manifest: %v", err), nil
	}

	emit(PatchProgress{Stage: "write", Detail: "publishing mod tree, archive and manifest", Done: 0, Total: len(built)})
	if !checkCtx() {
		return nil, ctx.Err()
	}
	reused, zipReused, stale, err := publishPatch(n.outputAbs, built, zipBytes, pkg, manBytes, st)
	if err != nil {
		return fail("publish: %v", err), nil
	}
	res.ReusedFiles = reused
	res.StaleRemoved = stale
	res.ZipReused = zipReused
	res.ManifestPath = path.Join(n.outputDisp, PatchManifestName)
	res.ManifestSHA = shaBytes(manBytes)
	res.Checks["atomic_output"] = true

	emit(PatchProgress{Stage: "verify", Detail: "verifying published mod tree and archive"})
	if err := verifyPublishedPatch(n.outputAbs, manifest, built); err != nil {
		return fail("post-build verification: %v", err), nil
	}
	res.Checks["post_build_verification"] = true

	res.Status = "PASS"
	res.Finished = time.Now()
	return res, nil
}

func firstErrors(errs []string, n int) []string {
	if n > len(errs) {
		n = len(errs)
	}
	return errs[:n]
}

func sortedUnique(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	cp := append([]string(nil), in...)
	sort.Strings(cp)
	out := cp[:0]
	for _, s := range cp {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}

func inventoryDigest(inv *InventoryReport) string {
	h := sha256.New()
	for _, f := range inv.Files {
		fmt.Fprintf(h, "%s\x00%s\x00%d\n", f.Path, f.SHA256, f.Size)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func patchBuildID(m *PatchManifest) string {
	input := struct {
		Edition       EnglishEdition   `json:"edition"`
		BuildVersion  string           `json:"build_version"`
		TargetVersion string           `json:"target_version"`
		Layout        string           `json:"layout"`
		ModRoot       string           `json:"mod_root"`
		SourceSHA     string           `json:"source_manifest_sha256"`
		OverlaySHA    string           `json:"overlay_sha256"`
		InventorySHA  string           `json:"inventory_sha256"`
		Composition   PatchComposition `json:"composition"`
		Files         []PatchFile      `json:"files"`
		Package       *PatchPackage    `json:"package,omitempty"`
	}{
		Edition:       m.Edition,
		BuildVersion:  m.BuildVersion,
		TargetVersion: m.TargetVersion,
		Layout:        m.Layout,
		ModRoot:       m.ModRoot,
		SourceSHA:     m.Source.ManifestSHA256,
		OverlaySHA:    m.Source.OverlaySHA256,
		InventorySHA:  m.Source.InventorySHA256,
		Composition:   m.Composition,
		Files:         m.Files,
		Package:       m.Package,
	}
	b, _ := marshalDeterministic(input)
	return shaBytes(b)[:16]
}

func loadPatchRecords(cfg Config, man *Manifest) ([]Record, map[string][]Record, error) {
	shardPaths := make([]string, 0, len(man.Files))
	seenPaths := map[string]bool{}
	manifestByPath := map[string]ManifestFile{}
	for _, f := range man.Files {
		if !safePatchRel(f.Path) {
			return nil, nil, fmt.Errorf("unsafe manifest path %q", f.Path)
		}
		if seenPaths[f.Path] {
			return nil, nil, fmt.Errorf("duplicate manifest path %q", f.Path)
		}
		seenPaths[f.Path] = true
		manifestByPath[f.Path] = f
		shardPaths = append(shardPaths, f.Path)
	}
	sort.Strings(shardPaths)

	var records []Record
	byBank := map[string][]Record{}
	ids := map[string]bool{}
	onDisk := map[string]bool{}
	err := filepath.WalkDir(cfg.TranslationsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") || d.Name() == "manifest.json" {
			return nil
		}
		rel, relErr := filepath.Rel(cfg.TranslationsDir, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "variants/") {
			return nil
		}
		onDisk[rel] = true
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(onDisk) != len(man.Files) {
		return nil, nil, fmt.Errorf("shard count %d != manifest files %d", len(onDisk), len(man.Files))
	}
	for _, rel := range shardPaths {
		full := filepath.Join(cfg.TranslationsDir, filepath.FromSlash(rel))
		info, err := os.Lstat(full)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, fmt.Errorf("%s: symlink rejected", rel)
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		mf := manifestByPath[rel]
		if shaBytes(b) != mf.SHA256 {
			return nil, nil, fmt.Errorf("%s: sha256 mismatch", rel)
		}
		var sh Shard
		if err := json.Unmarshal(b, &sh); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", rel, err)
		}
		if sh.SchemaVersion != 1 {
			return nil, nil, fmt.Errorf("%s: schema_version %d", rel, sh.SchemaVersion)
		}
		if len(sh.Records) != mf.Records {
			return nil, nil, fmt.Errorf("%s: records %d != manifest %d", rel, len(sh.Records), mf.Records)
		}
		for _, r := range sh.Records {
			if r.RecordID == "" {
				return nil, nil, fmt.Errorf("%s: empty record_id", rel)
			}
			if ids[r.RecordID] {
				return nil, nil, fmt.Errorf("duplicate record_id %s", r.RecordID)
			}
			ids[r.RecordID] = true
			records = append(records, r)
			byBank[r.Source.Bank] = append(byBank[r.Source.Bank], r)
		}
	}
	return records, byBank, nil
}

func composePatchPlan(plan *patchPlan, progress func(done, total int, detail string)) (PatchComposition, error) {
	comp := PatchComposition{Banks: len(plan.bankByName), Records: len(plan.records)}
	bankNames := make([]string, 0, len(plan.byBank))
	for b := range plan.byBank {
		bankNames = append(bankNames, b)
	}
	sort.Strings(bankNames)

	seenEN := map[string]map[int]string{}
	seenJP := map[string]map[int]string{}
	for _, bankName := range bankNames {
		bank := plan.bankByName[bankName]
		if bank == nil {
			return comp, fmt.Errorf("record references an unknown bank %q", bankName)
		}
		records := plan.byBank[bankName]
		for _, rec := range records {
			if err := validatePatchRecord(rec, bank); err != nil {
				return comp, fmt.Errorf("%s: %w", rec.RecordID, err)
			}
			idx := rec.Source.EntryIndex
			if rec.Text.OfficialEN != nil {
				if seenEN[bankName] == nil {
					seenEN[bankName] = map[int]string{}
				}
				if old, ok := seenEN[bankName][idx]; ok {
					return comp, fmt.Errorf("USen bank %s slot %d is claimed by both %s and %s", bankName, idx, old, rec.RecordID)
				}
				seenEN[bankName][idx] = rec.RecordID
			}
			if rec.Text.JP != nil {
				if seenJP[bankName] == nil {
					seenJP[bankName] = map[int]string{}
				}
				if old, ok := seenJP[bankName][idx]; ok {
					return comp, fmt.Errorf("JP bank %s slot %d is claimed by both %s and %s", bankName, idx, old, rec.RecordID)
				}
				seenJP[bankName][idx] = rec.RecordID
			}
		}
	}

	total := len(plan.records)
	for i, rec := range plan.records {
		if progress != nil && (i == 0 || i%1000 == 0 || i == total-1) {
			progress(i, total, rec.RecordID)
		}
		if rec.Text.OfficialEN == nil {
			comp.NotEmitted++
			continue
		}
		sel, err := SelectEffectiveEN(rec, plan.normalized.Edition, plan.overlay)
		if err != nil {
			return comp, fmt.Errorf("%s: %w", rec.RecordID, err)
		}
		if !sel.Emitted {
			comp.NotEmitted++
			continue
		}
		comp.Emitted++
		if sel.Source == EffectiveFromOverride {
			comp.Overrides++
		}
		if sel.Text == "" {
			comp.Empty++
		}
		raw, err := msbt.DecodeText(sel.Text)
		if err != nil {
			return comp, fmt.Errorf("%s: effective text: %w", rec.RecordID, err)
		}
		if bytes.IndexByte(raw, 0) >= 0 {
			return comp, fmt.Errorf("%s: effective text contains an embedded NUL", rec.RecordID)
		}
		if !utf8.Valid(raw) {
			return comp, fmt.Errorf("%s: effective text is not valid UTF-8", rec.RecordID)
		}
		bank := plan.bankByName[rec.Source.Bank]
		idx := rec.Source.EntryIndex
		original := bank.EN.File.TXT2.Strings[idx]
		if bytes.Equal(raw, original) {
			comp.Unchanged++
			continue
		}
		if rec.Text.OfficialEN != nil {
			if err := checkReplacementSafety(sel.Text, *rec.Text.OfficialEN); err != nil {
				// The record is not dropped: the original official slot stays
				// untouched, and the safety fallback is recorded in the manifest.
				comp.Fallbacks++
				plan.warnings = append(plan.warnings, fmt.Sprintf("%s: %v; retained official_en", rec.RecordID, err))
				continue
			}
		}
		if plan.replace[rec.Source.Bank] == nil {
			plan.replace[rec.Source.Bank] = map[int][]byte{}
		}
		plan.replace[rec.Source.Bank][idx] = append([]byte(nil), raw...)
		plan.changedFile[rec.Source.Bank]++
		comp.Changed++
	}
	comp.ChangedBanks = len(plan.replace)
	return comp, nil
}

func validatePatchRecord(rec Record, bank *Bank) error {
	if rec.Source.Bank == "" {
		return fmt.Errorf("source.bank is empty")
	}
	if rec.Source.EntryIndex < 0 {
		return fmt.Errorf("source.entry_index is negative")
	}
	if rec.Text.JP == nil && rec.Text.OfficialEN == nil {
		return nil
	}
	if rec.Text.JP != nil {
		if bank.JP == nil {
			return fmt.Errorf("JP source bank is missing")
		}
		if err := validatePatchSide(rec, bank.JP, rec.Source.JPAsset, rec.Source.JPSourceSHA256, *rec.Text.JP); err != nil {
			return fmt.Errorf("JP: %w", err)
		}
	}
	if rec.Text.OfficialEN != nil {
		if bank.EN == nil {
			return fmt.Errorf("USen source bank is missing")
		}
		if err := validatePatchSide(rec, bank.EN, rec.Source.OfficialENAsset, rec.Source.OfficialENSourceSHA256, *rec.Text.OfficialEN); err != nil {
			return fmt.Errorf("USen: %w", err)
		}
	}
	return nil
}

func validatePatchSide(rec Record, side *Side, asset, sourceSHA *string, encoded string) error {
	idx := rec.Source.EntryIndex
	if idx >= len(side.File.TXT2.Strings) || idx >= len(side.Text) {
		return fmt.Errorf("entry index %d out of range for %s (%d records)", idx, side.AssetPath, len(side.Text))
	}
	if asset == nil {
		return fmt.Errorf("source asset path is missing")
	}
	if *asset != side.AssetPath {
		return fmt.Errorf("source asset %q does not match authenticated asset %q", *asset, side.AssetPath)
	}
	if sourceSHA == nil {
		return fmt.Errorf("source hash is missing")
	}
	if *sourceSHA != side.CompressedSHA {
		return fmt.Errorf("source hash does not match authenticated %s", side.AssetPath)
	}
	if label := side.Labels[uint32(idx)]; rec.Source.Label != label {
		return fmt.Errorf("source label %q does not match authenticated label %q at index %d", rec.Source.Label, label, idx)
	}
	raw, err := msbt.DecodeText(encoded)
	if err != nil {
		return fmt.Errorf("text token decode: %w", err)
	}
	if !bytes.Equal(raw, side.File.TXT2.Strings[idx]) {
		return fmt.Errorf("text fidelity mismatch at index %d", idx)
	}
	return nil
}

func checkReplacementSafety(effective, official string) error {
	if _, err := msbt.DecodeText(effective); err != nil {
		return fmt.Errorf("effective text token decode: %w", err)
	}
	a, err := controlTokens(effective)
	if err != nil {
		return fmt.Errorf("effective text control token: %w", err)
	}
	b, err := controlTokens(official)
	if err != nil {
		return fmt.Errorf("official text control token: %w", err)
	}
	if len(a) != len(b) {
		return fmt.Errorf("control sequence count changed (%d -> %d)", len(b), len(a))
	}
	for i := range a {
		if a[i] != b[i] {
			return fmt.Errorf("control sequence changed at position %d (%s -> %s)", i, b[i], a[i])
		}
	}
	return nil
}

func controlTokens(encoded string) ([]string, error) {
	var out []string
	for i := 0; i < len(encoded); {
		j := strings.Index(encoded[i:], "<#")
		if j < 0 {
			break
		}
		start := i + j
		end := strings.IndexByte(encoded[start:], '>')
		if end < 0 {
			return nil, fmt.Errorf("unterminated token")
		}
		end += start
		tok := encoded[start+2 : end]
		switch {
		case strings.HasPrefix(tok, "TAG:"), strings.HasPrefix(tok, "TAGEND:"), strings.HasPrefix(tok, "CTRL:"):
			out = append(out, tok)
		case strings.HasPrefix(tok, "LIT:"):
			// A literal '<' is not a structural control.
		default:
			return nil, fmt.Errorf("unknown token %q", tok)
		}
		i = end + 1
	}
	return out, nil
}

func rebuildPatchBanks(plan *patchPlan, progress func(done, total int, detail string)) (map[string]*builtBank, error) {
	bankNames := make([]string, 0, len(plan.replace))
	for b := range plan.replace {
		bankNames = append(bankNames, b)
	}
	sort.Strings(bankNames)
	out := make(map[string]*builtBank, len(bankNames))
	for i, bankName := range bankNames {
		if progress != nil {
			progress(i, len(bankNames), bankName)
		}
		bank := plan.bankByName[bankName]
		if bank == nil || bank.EN == nil {
			return nil, fmt.Errorf("%s: USen source bank is missing", bankName)
		}
		replace := plan.replace[bankName]
		rel := path.Join(plan.modRoot, "romfs", filepath.ToSlash(bank.EN.AssetPath))
		if !safePatchRel(rel) || !strings.HasPrefix(rel, plan.modRoot+"/romfs/Msg/USen/") {
			return nil, fmt.Errorf("%s: unsafe output path %q", bankName, rel)
		}

		cacheKey := patchBankCacheKey(patchCacheVersion, bank.EN.AssetPath, bank.EN.CompressedSHA, replace)
		cachePath := filepath.Join(plan.normalized.cacheAbs, cacheKey+".msbt.zst")
		if compressed, encoded, parsed, ok := readValidatedBankCache(cachePath, bank.EN.File, replace); ok {
			out[rel] = &builtBank{
				file: PatchFile{
					Path:                   rel,
					Bank:                   bankName,
					Records:                len(parsed.TXT2.Strings),
					ChangedRecords:         len(replace),
					DecompressedSHA256:     shaBytes(encoded),
					CompressedSHA256:       shaBytes(compressed),
					CompressedSize:         int64(len(compressed)),
					DecompressedSize:       len(encoded),
					SourceCompressedSHA256: bank.EN.CompressedSHA,
				},
				encoded:  encoded,
				compress: compressed,
				cacheHit: true,
			}
			continue
		}

		src, err := msbt.Parse(bank.EN.Decompressed)
		if err != nil {
			return nil, fmt.Errorf("%s: parse source: %w", bankName, err)
		}
		indices := make([]int, 0, len(replace))
		for idx := range replace {
			indices = append(indices, idx)
		}
		sort.Ints(indices)
		for _, idx := range indices {
			if idx < 0 || idx >= len(src.TXT2.Strings) {
				return nil, fmt.Errorf("%s: replacement index %d out of range", bankName, idx)
			}
			if err := src.ReplaceText(idx, replace[idx]); err != nil {
				return nil, fmt.Errorf("%s: replace %d: %w", bankName, idx, err)
			}
		}
		encoded, err := src.Encode()
		if err != nil {
			return nil, fmt.Errorf("%s: encode: %w", bankName, err)
		}
		outFile, err := msbt.Parse(encoded)
		if err != nil {
			return nil, fmt.Errorf("%s: reparse rebuilt bank: %w", bankName, err)
		}
		if err := verifyRebuiltBank(bank.EN.File, outFile, replace); err != nil {
			return nil, fmt.Errorf("%s: %w", bankName, err)
		}
		compressed := zstd.Encode(encoded)
		back, err := DecompressZstd(compressed)
		if err != nil {
			return nil, fmt.Errorf("%s: decompress rebuilt bank: %w", bankName, err)
		}
		if !bytes.Equal(back, encoded) {
			return nil, fmt.Errorf("%s: compression roundtrip mismatch", bankName)
		}
		if _, err := msbt.Parse(back); err != nil {
			return nil, fmt.Errorf("%s: parse decompressed rebuilt bank: %w", bankName, err)
		}
		if err := writePatchBankCache(cachePath, compressed); err != nil {
			plan.warnings = append(plan.warnings, fmt.Sprintf("%s: rebuild cache not written: %v", bankName, err))
		}
		out[rel] = &builtBank{
			file: PatchFile{
				Path:                   rel,
				Bank:                   bankName,
				Records:                len(outFile.TXT2.Strings),
				ChangedRecords:         len(replace),
				DecompressedSHA256:     shaBytes(encoded),
				CompressedSHA256:       shaBytes(compressed),
				CompressedSize:         int64(len(compressed)),
				DecompressedSize:       len(encoded),
				SourceCompressedSHA256: bank.EN.CompressedSHA,
			},
			encoded:  encoded,
			compress: compressed,
		}
	}
	if progress != nil {
		progress(len(bankNames), len(bankNames), "")
	}
	return out, nil
}

func patchBankCacheKey(version, assetPath, sourceSHA string, replace map[int][]byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\n", version, assetPath, sourceSHA)
	idx := make([]int, 0, len(replace))
	for i := range replace {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		fmt.Fprintf(h, "%d\x00", i)
		h.Write(replace[i])
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readValidatedBankCache(cachePath string, src *msbt.File, replace map[int][]byte) (compressed, encoded []byte, parsed *msbt.File, ok bool) {
	info, err := os.Lstat(cachePath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, nil, nil, false
	}
	compressed, err = os.ReadFile(cachePath)
	if err != nil || len(compressed) == 0 {
		return nil, nil, nil, false
	}
	encoded, err = DecompressZstd(compressed)
	if err != nil {
		return nil, nil, nil, false
	}
	parsed, err = msbt.Parse(encoded)
	if err != nil {
		return nil, nil, nil, false
	}
	if err := verifyRebuiltBank(src, parsed, replace); err != nil {
		return nil, nil, nil, false
	}
	return compressed, encoded, parsed, true
}

func writePatchBankCache(cachePath string, data []byte) error {
	dir := filepath.Dir(cachePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".fefw-cache-*.tmp")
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
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, cachePath); err != nil {
		return err
	}
	remove = false
	return nil
}

func verifyRebuiltBank(src, out *msbt.File, replace map[int][]byte) error {
	if src.TXT2 == nil || out.TXT2 == nil {
		return fmt.Errorf("rebuilt bank has no TXT2 section")
	}
	if len(src.TXT2.Strings) != len(out.TXT2.Strings) {
		return fmt.Errorf("text count changed %d -> %d", len(src.TXT2.Strings), len(out.TXT2.Strings))
	}
	for i := range src.TXT2.Strings {
		want := src.TXT2.Strings[i]
		if raw, ok := replace[i]; ok {
			want = raw
		}
		if !bytes.Equal(out.TXT2.Strings[i], want) {
			return fmt.Errorf("text %d differs after rebuild", i)
		}
	}
	if len(src.Sections) != len(out.Sections) {
		return fmt.Errorf("section count changed %d -> %d", len(src.Sections), len(out.Sections))
	}
	for i := range src.Sections {
		a, b := &src.Sections[i], &out.Sections[i]
		if a.Magic != b.Magic {
			return fmt.Errorf("section %d magic changed %q -> %q", i, a.Magic, b.Magic)
		}
		if a.Magic == "TXT2" {
			continue
		}
		if !bytes.Equal(a.Data, b.Data) {
			return fmt.Errorf("non-text section %s changed", a.Magic)
		}
	}
	return nil
}

func publishPatch(out string, built map[string]*builtBank, zipData []byte, pkg *PatchPackage, manifestBytes []byte, st *patchOutputState) (reused int, zipReused bool, stale int, err error) {
	paths := make([]string, 0, len(built))
	for p := range built {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	if err := os.MkdirAll(out, 0o755); err != nil {
		return 0, false, 0, err
	}
	// If publication fails before the manifest is replaced, remove the files
	// that were newly created by this attempt. Files owned by the previous
	// manifest are left in place: the old manifest still authenticates their
	// paths, and the next build will replace them.
	var newFiles []string
	cleanupNew := func() {
		for _, p := range newFiles {
			_ = os.Remove(filepath.Join(out, filepath.FromSlash(p)))
		}
	}
	for _, p := range paths {
		full := filepath.Join(out, filepath.FromSlash(p))
		existed := false
		if st == nil || !st.owned[p] {
			if _, statErr := os.Lstat(full); statErr == nil {
				existed = true
			}
		} else {
			existed = true
		}
		ok, err := writePatchFile(full, built[p].compress)
		if err != nil {
			cleanupNew()
			return reused, false, 0, fmt.Errorf("%s: %w", p, err)
		}
		if ok {
			reused++
		} else if !existed {
			newFiles = append(newFiles, p)
		}
	}
	if pkg != nil && pkg.Path != "" && len(zipData) > 0 {
		full := filepath.Join(out, filepath.FromSlash(pkg.Path))
		existed := false
		if st == nil || !st.owned[pkg.Path] {
			if _, statErr := os.Lstat(full); statErr == nil {
				existed = true
			}
		} else {
			existed = true
		}
		ok, err := writePatchFile(full, zipData)
		if err != nil {
			cleanupNew()
			return reused, false, 0, fmt.Errorf("%s: %w", pkg.Path, err)
		}
		zipReused = ok
		if !ok && !existed {
			newFiles = append(newFiles, pkg.Path)
		}
	}
	if st != nil && st.manifest != nil {
		keep := map[string]bool{PatchManifestName: true}
		for _, f := range built {
			keep[f.file.Path] = true
		}
		if pkg != nil && pkg.Path != "" {
			keep[pkg.Path] = true
		}
		for owned := range st.owned {
			if keep[owned] {
				continue
			}
			if err := os.Remove(filepath.Join(out, filepath.FromSlash(owned))); err != nil && !os.IsNotExist(err) {
				cleanupNew()
				return reused, zipReused, stale, fmt.Errorf("remove stale %s: %w", owned, err)
			}
			stale++
		}
		pruneEmptyPatchDirs(out)
	}
	// The manifest is the publication point and is always replaced after every
	// bank file, the archive and stale owned files.
	if _, err := writePatchFile(filepath.Join(out, PatchManifestName), manifestBytes); err != nil {
		cleanupNew()
		return reused, zipReused, stale, fmt.Errorf("%s: %w", PatchManifestName, err)
	}
	return reused, zipReused, stale, nil
}

func pruneEmptyPatchDirs(out string) {
	var dirs []string
	_ = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && p != out {
			dirs = append(dirs, p)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool {
		return strings.Count(dirs[i], string(filepath.Separator)) > strings.Count(dirs[j], string(filepath.Separator))
	})
	for _, dir := range dirs {
		_ = os.Remove(dir)
	}
}

func writePatchFile(path string, data []byte) (reused bool, err error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return true, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, ".fefw-patch-*.tmp")
	if err != nil {
		return false, err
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
		return false, err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return false, err
	}
	remove = false
	return false, nil
}

func verifyPublishedPatch(out string, manifest *PatchManifest, built map[string]*builtBank) error {
	raw, err := os.ReadFile(filepath.Join(out, PatchManifestName))
	if err != nil {
		return err
	}
	var onDisk PatchManifest
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if onDisk.SchemaVersion != 1 || onDisk.Kind != "fefw-patch" || onDisk.ReleaseReady {
		return fmt.Errorf("manifest identity or release flag is invalid")
	}
	if onDisk.Edition != manifest.Edition || onDisk.BuildID != manifest.BuildID {
		return fmt.Errorf("manifest edition or build id changed")
	}
	if onDisk.Layout != manifest.Layout || onDisk.ModRoot != manifest.ModRoot {
		return fmt.Errorf("manifest layout or mod root changed")
	}
	if onDisk.Validation.LoaderConfirmed != "UNKNOWN_NOT_TESTED" || onDisk.Validation.InGameConfirmed != "UNKNOWN_NOT_TESTED" {
		return fmt.Errorf("manifest claims unverified runtime confirmation")
	}
	expected := map[string]bool{PatchManifestName: true}
	for _, f := range manifest.Files {
		expected[f.Path] = true
		b, ok := built[f.Path]
		if !ok {
			return fmt.Errorf("manifest lists an unknown file %s", f.Path)
		}
		full := filepath.Join(out, filepath.FromSlash(f.Path))
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", f.Path)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		if shaBytes(data) != f.CompressedSHA256 {
			return fmt.Errorf("%s compressed hash mismatch", f.Path)
		}
		if !bytes.Equal(data, b.compress) {
			return fmt.Errorf("%s compressed bytes differ from the built plan", f.Path)
		}
		rawText, err := DecompressZstd(data)
		if err != nil {
			return fmt.Errorf("%s decompress: %w", f.Path, err)
		}
		if shaBytes(rawText) != f.DecompressedSHA256 {
			return fmt.Errorf("%s decompressed hash mismatch", f.Path)
		}
		if !bytes.Equal(rawText, b.encoded) {
			return fmt.Errorf("%s decompressed bytes differ from the built plan", f.Path)
		}
		f2, err := msbt.Parse(rawText)
		if err != nil {
			return fmt.Errorf("%s parse: %w", f.Path, err)
		}
		if len(f2.TXT2.Strings) != f.Records {
			return fmt.Errorf("%s text count %d != manifest %d", f.Path, len(f2.TXT2.Strings), f.Records)
		}
	}
	if manifest.Package != nil {
		pkg := manifest.Package
		if !safePatchRel(pkg.Path) || !strings.HasPrefix(pkg.Path, patchDistDir+"/") {
			return fmt.Errorf("unsafe package path %q", pkg.Path)
		}
		expected[pkg.Path] = true
		data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(pkg.Path)))
		if err != nil {
			return err
		}
		if shaBytes(data) != pkg.SHA256 || int64(len(data)) != pkg.Size {
			return fmt.Errorf("package archive hash or size mismatch")
		}
		if err := verifyPatchArchive(data, manifest.ModRoot, built); err != nil {
			return fmt.Errorf("package archive: %w", err)
		}
	}
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(out, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", rel)
		}
		if !expected[rel] {
			return fmt.Errorf("unexpected file in output: %s", rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}
