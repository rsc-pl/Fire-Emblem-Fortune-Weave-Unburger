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
	patchDistRel        = ".local/dist"
	patchModHonorifics  = "FEFW-UNBURGER-Honorifics"
	patchModNoHonorific = "FEFW-UNBURGER-No-Honorifics"
	// patchFPSModRoot is the dedicated mod folder for the opt-in FPS IPS. The
	// emulator collects patches from every mod folder, so this folder can sit
	// beside the edition folder without replacing its undub voice IPS.
	patchFPSModRoot     = "FEFW-FPS60"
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
	// DistDir is the project-relative directory that receives every final
	// user-facing build artifact (ZIP archives, the manifest copy and the
	// optional FPS artifact). It defaults to .local/dist. The directory is
	// separate from OutputDir so a deliverable is never buried inside a
	// per-edition build tree.
	DistDir string
	// NoUndub disables the default Japanese-voice (undub) delivery: both the
	// version-locked exefs/main patch and the RomFS voice path table. A normal
	// build leaves this false and fails closed when either source is missing or
	// does not match its recorded identity.
	NoUndub bool
	// BuildFPS is the explicit opt-in for the 60 Hz timing patch. It is false
	// for every default build. When true, the build adds one standalone,
	// build-id-locked FPS IPS and one separate FPS mod-folder archive to
	// DistDir. The artifact is never merged into the edition ZIP or the
	// edition's mod tree, so a default build contains no FPS record at all.
	BuildFPS bool
	// SkipVoiceExeFSPatch disables the version-locked exefs/main voice patch.
	// It exists only for hermetic unit-test fixtures that have no executable;
	// production callers must leave it false so a missing or updated
	// executable fails closed.
	SkipVoiceExeFSPatch bool `json:"-"`
	// SkipVoiceRomFSPatch disables the romfs voice-path table overlay. It
	// exists only for hermetic unit-test fixtures without Sound/V_*.bin;
	// production callers must leave it false so a missing or changed table
	// fails closed.
	SkipVoiceRomFSPatch bool `json:"-"`
	// TitleLogoPath optionally overrides the documented location of the
	// prepared title-screen plate. An empty value means the documented
	// default (TitleLogoInputRelPath). An absent file means "no logo
	// replacement", which is the behaviour every earlier build had.
	TitleLogoPath string
	// SkipTitleLogo explicitly disables the title-screen replacement even when
	// a plate is present. It is an operator opt-out, never a silent fallback.
	SkipTitleLogo bool
}

// buildVoiceExeFSPatchForBuild is the default voice-patch producer. It exists
// as an indirection so packaging tests can exercise the default undub path
// without the private executable; production always uses BuildVoiceExeFSPatch.
var buildVoiceExeFSPatchForBuild = BuildVoiceExeFSPatch

// buildFPSExeFSPatchForBuild is the FPS producer used only by the opt-in
// packaging path. Packaging tests replace it with the pinned 139-byte image so
// the artifact and archive layout can be exercised without the private
// executable; production always uses BuildFPS60ExeFSPatch, which authenticates
// the image and the exact artifact SHA-256.
var buildFPSExeFSPatchForBuild = BuildFPS60ExeFSPatch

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
	Format                 string `json:"format,omitempty"` // empty = msbt.zst for legacy manifests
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
	// RealEN counts emitted records whose canonical text has a non-null
	// real_en, including no-honorifics overrides. OfficialEN counts emitted
	// records that intentionally use official_en because real_en is null.
	RealEN     int `json:"real_en"`
	OfficialEN int `json:"official_en"`
	// Fallbacks counts only the intentional official_en fallback path (a
	// replacement attempt for a record with null real_en that cannot pass the
	// structural guard). Unsafe non-null real_en replacements are counted in
	// Rejections instead and never share the fallback path.
	Fallbacks int `json:"safety_fallbacks"`
	// Rejections counts non-null real_en replacements rejected by the
	// source-aware safety check. They keep the authenticated official slot and
	// block release-ready marking; they are never silent fallbacks.
	Rejections       int      `json:"rejected_unsafe_real_en"`
	RejectedExamples []string `json:"rejected_examples,omitempty"`
	Overrides        int      `json:"no_honorifics_overrides"`
	Empty            int      `json:"emitted_empty"`
	// OfficialTextRepairs counts canonical jp/official_en values that were
	// truncated at an embedded NUL by an older importer and were restored from
	// the authenticated source before composition.
	OfficialTextRepairs int `json:"official_text_repairs"`
}

// ReleaseReady reports whether the composition has no unsafe replacement that
// was rejected. The patch build itself remains TEST / INCOMPLETE for unrelated
// runtime reasons; this method only answers the replacement-safety question.
func (c PatchComposition) ReleaseReady() bool {
	return c.Rejections == 0
}

// ReleaseBlockers renders the record-level reasons release readiness is blocked.
func (c PatchComposition) ReleaseBlockers() []string {
	return append([]string(nil), c.RejectedExamples...)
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
	ReleaseBlocked       bool             `json:"release_blocked"`
	ReleaseBlockers      []string         `json:"release_blockers,omitempty"`
	Edition              EnglishEdition   `json:"edition"`
	BuildVersion         string           `json:"build_version"`
	ModVersion           string           `json:"mod_version"`
	BuildID              string           `json:"build_id"`
	TargetVersion        string           `json:"target_version"`
	Layout               string           `json:"layout"`
	ModRoot              string           `json:"mod_root"`
	Source               PatchSource      `json:"source"`
	Composition          PatchComposition `json:"composition"`
	Files                []PatchFile      `json:"files"`
	Package              *PatchPackage    `json:"package,omitempty"`
	ExeFS                *ExeFSVoicePatch `json:"exefs_patch,omitempty"`
	RomFSVoice           *VoiceTablePatch `json:"romfs_voice,omitempty"`
	TitleLogo            *TitleLogoPatch  `json:"title_logo,omitempty"`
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
	ModVersion    string         `json:"mod_version"`
	OutputDir     string         `json:"output_dir"`
	DistDir       string         `json:"dist_dir"`
	ManifestPath  string         `json:"manifest_path"`
	ManifestSHA   string         `json:"manifest_sha256,omitempty"`

	Banks          int   `json:"banks"`
	ChangedBanks   int   `json:"changed_banks"`
	Records        int   `json:"records"`
	Emitted        int   `json:"emitted"`
	Changed        int   `json:"changed_records"`
	Unchanged      int   `json:"unchanged_records"`
	NotEmitted     int   `json:"not_emitted_records"`
	RealEN         int   `json:"real_en"`
	OfficialEN     int   `json:"official_en"`
	Fallbacks      int   `json:"safety_fallbacks"`
	Rejections     int   `json:"rejected_unsafe_real_en"`
	Overrides      int   `json:"no_honorifics_overrides"`
	Empty          int   `json:"emitted_empty"`
	OfficialRepair int   `json:"official_text_repairs"`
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

	ExeFSPath          string   `json:"exefs_patch_path,omitempty"`
	ExeFSInstall       []string `json:"exefs_install_paths,omitempty"`
	ExeFSSHA           string   `json:"exefs_patch_sha256,omitempty"`
	ExeFSSize          int64    `json:"exefs_patch_size,omitempty"`
	ExeFSBuildID       string   `json:"exefs_build_id,omitempty"`
	ExeFSArchiveName   string   `json:"exefs_archive_name,omitempty"`
	ExeFSArchivePath   string   `json:"exefs_archive_path,omitempty"`
	ExeFSArchiveSHA    string   `json:"exefs_archive_sha256,omitempty"`
	ExeFSArchiveSize   int64    `json:"exefs_archive_size,omitempty"`
	RomFSVoicePath     string   `json:"romfs_voice_path,omitempty"`
	RomFSVoiceSHA      string   `json:"romfs_voice_sha256,omitempty"`
	RomFSVoiceSize     int64    `json:"romfs_voice_size,omitempty"`
	RomFSVoiceMapped   int      `json:"romfs_voice_mapped"`
	RomFSVoiceUnmapped int      `json:"romfs_voice_unmapped"`
	RomFSVoiceEntries  int      `json:"romfs_voice_entries"`

	// TitleLogo describes the optional title-screen plate replacement. It is
	// empty when no plate is present, so an ordinary build keeps the shipped
	// logo and leaves no modified archive behind.
	TitleLogoPath      string `json:"title_logo_path,omitempty"`
	TitleLogoSHA       string `json:"title_logo_sha256,omitempty"`
	TitleLogoInputPath string `json:"title_logo_input_path,omitempty"`
	TitleLogoInputSHA  string `json:"title_logo_input_sha256,omitempty"`
	TitleLogoArchive   string `json:"title_logo_archive_sha256,omitempty"`
	// TitleLogoCacheHit reports whether this invocation reused a cached rebuilt
	// archive. It is result metadata only: the build manifest serialises
	// identically for a cached and a fresh build of the same inputs.
	TitleLogoCacheHit bool `json:"title_logo_cache_hit,omitempty"`

	// Opt-in 60 Hz artifacts. All are final deliverables and land directly in
	// DistDir, separately from the edition ZIP. They stay empty for a default
	// build.
	FPS60Path        string `json:"fps60_path,omitempty"`
	FPS60SHA         string `json:"fps60_sha256,omitempty"`
	FPS60Size        int64  `json:"fps60_size,omitempty"`
	FPS60ArchiveName string `json:"fps60_archive_name,omitempty"`
	FPS60ArchivePath string `json:"fps60_archive_path,omitempty"`
	FPS60ArchiveSHA  string `json:"fps60_archive_sha256,omitempty"`
	FPS60ArchiveSize int64  `json:"fps60_archive_size,omitempty"`

	// ManifestDistPath is the user-facing copy of BUILD_MANIFEST.json placed
	// directly in DistDir with a distinct name. The build-tree manifest stays
	// the authoritative record; this copy exists so every final deliverable is
	// in one directory.
	ManifestDistPath string `json:"manifest_dist_path,omitempty"`
	ManifestDistSHA  string `json:"manifest_dist_sha256,omitempty"`

	// Manifest sync outcome. The canonical manifest is reconciled with the
	// working-tree shards before any bank is rebuilt, so a manual real_en edit
	// never requires manual manifest regeneration.
	ManifestSyncStatus  string `json:"manifest_sync_status,omitempty"`
	ManifestSyncChanged bool   `json:"manifest_sync_changed"`
	ManifestSyncTouched int    `json:"manifest_sync_touched"`
	ManifestSyncSHA     string `json:"manifest_sync_sha256,omitempty"`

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
	ModVersion       string         `json:"mod_version"`
	OutputDir        string         `json:"output_dir"`
	DistDir          string         `json:"dist_dir"`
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
	// TitleLogo reports the resolved replacement plate: absent, valid or
	// invalid. An invalid plate is a blocking error.
	TitleLogo TitleLogoOption `json:"title_logo"`
	Warnings  []string        `json:"warnings,omitempty"`
	Errors    []string        `json:"errors,omitempty"`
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

// DefaultPatchDistDir returns the project-relative directory that receives
// every final user-facing artifact. It is git-ignored as part of .local/ and is
// intentionally outside the per-edition build tree.
func DefaultPatchDistDir(cfg Config) string {
	return filepath.ToSlash(filepath.Join(".local", "dist"))
}

// PatchArchiveName returns the stable, human-readable ZIP name for one edition.
// The name carries the edition, the patch build version, the mod version read
// from version.txt and the recorded game target version, so two editions, two
// mod versions and two game builds never collide.
//
// The three versions are deliberately separate segments:
//
//   - build- is the patch build identity (DefaultPatchVersion or the caller's
//     -build-version);
//   - mod- is the UNBURGER mod version read from version.txt at build time;
//   - game- is the recorded target game version, which is never inferred and
//     stays UNKNOWN when unauthenticated.
//
// An empty or invalid mod version is an error: the builder must never emit a
// ZIP whose mod segment is a placeholder or a silently invented default.
func PatchArchiveName(edition EnglishEdition, buildVersion, modVersion, targetVersion string) (string, error) {
	mod, err := archiveModVersionSegment(modVersion)
	if err != nil {
		return "", err
	}
	return PatchModDir(edition) + "-build-" + sanitizePatchVersion(buildVersion) +
		"-mod-" + mod +
		"-game-" + sanitizePatchVersion(targetVersion) + ".zip", nil
}

// PatchExeFSArchiveName returns the ready-to-extract ExeFS-patch archive name.
func PatchExeFSArchiveName(edition EnglishEdition, buildVersion, modVersion, targetVersion string) (string, error) {
	mod, err := archiveModVersionSegment(modVersion)
	if err != nil {
		return "", err
	}
	return PatchModDir(edition) + "-exefs-patches-build-" + sanitizePatchVersion(buildVersion) +
		"-mod-" + mod +
		"-game-" + sanitizePatchVersion(targetVersion) + ".zip", nil
}

// PatchFPSModDir returns the dedicated mod folder that carries only the
// opt-in FPS IPS. The emulator collects patches from every mod folder, so this
// folder stays separate from both edition folders.
func PatchFPSModDir() string {
	return patchFPSModRoot
}

// PatchFPSArchiveName returns the name of the separate, opt-in FPS archive.
// The FPS artifact is edition-independent: both editions share the same
// build-id-locked timing patch, so a second opt-in build reuses the same file.
func PatchFPSArchiveName(buildVersion, modVersion, targetVersion string) (string, error) {
	mod, err := archiveModVersionSegment(modVersion)
	if err != nil {
		return "", err
	}
	return "FEFW-UNBURGER-FPS60-patches-build-" + sanitizePatchVersion(buildVersion) +
		"-mod-" + mod +
		"-game-" + sanitizePatchVersion(targetVersion) + ".zip", nil
}

// PatchFPSIPSName returns the standalone FPS IPS name placed directly in the
// dist directory. The build id is the same identity the runtime reports; the
// FPS60 prefix keeps it clearly distinct from the undub voice IPS.
func PatchFPSIPSName(buildID string) string {
	return "FEFW-UNBURGER-FPS60-" + strings.ToUpper(strings.TrimSpace(buildID)) + ".ips"
}

// PatchManifestDistName returns the user-facing copy name of the edition patch
// manifest. It is written directly in DistDir so every final build record and
// deliverable shares one location.
func PatchManifestDistName(edition EnglishEdition, buildVersion, modVersion, targetVersion string) (string, error) {
	mod, err := archiveModVersionSegment(modVersion)
	if err != nil {
		return "", err
	}
	return PatchModDir(edition) + "-build-" + sanitizePatchVersion(buildVersion) +
		"-mod-" + mod +
		"-game-" + sanitizePatchVersion(targetVersion) + "-BUILD_MANIFEST.json", nil
}

// archiveModVersionSegment validates the mod version used in a published file
// name. The value comes from LoadModVersion, so it is already a strict semantic
// version; the empty case is still rejected explicitly because that is exactly
// the silent "unknown" ZIP this guard exists to prevent.
func archiveModVersionSegment(modVersion string) (string, error) {
	trimmed := strings.TrimSpace(modVersion)
	if trimmed == "" {
		return "", fmt.Errorf("mod version is empty: %s must contain a semantic version before any archive name is built", ModVersionFileName)
	}
	if !modVersionSemverRE.MatchString(trimmed) {
		return "", fmt.Errorf("mod version %q from %s is not a valid semantic version; archive names require MAJOR.MINOR.PATCH with optional -prerelease and +build metadata",
			trimmed, ModVersionFileName)
	}
	// Keep the segment filesystem-safe without losing the prerelease/build
	// distinction: "+" (build metadata) becomes "_", while "-" (prerelease)
	// is preserved. The sanitizer only runs after validation, so its default
	// fallback can never be reached for this segment.
	return sanitizePatchVersion(strings.ReplaceAll(trimmed, "+", "_")), nil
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
	projectRoot  string
	modVersion   string
	outputAbs    string
	outputDisp   string
	overlayAbs   string
	cacheAbs     string
	cacheDisp    string
	distAbs      string
	distDisp     string
	titleLogoAbs string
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
	if opt.NoUndub {
		opt.SkipVoiceExeFSPatch = true
		opt.SkipVoiceRomFSPatch = true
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

	dist := opt.DistDir
	if dist == "" {
		dist = DefaultPatchDistDir(cfg)
	}
	if !filepath.IsAbs(dist) {
		dist = filepath.Join(root, dist)
	}
	dist, err = filepath.Abs(dist)
	if err != nil {
		return nil, fmt.Errorf("dist directory: %w", err)
	}
	dist = filepath.Clean(dist)
	if err := checkPatchDistLocation(root, cfg, dist); err != nil {
		return nil, err
	}
	distRel, relErr := filepath.Rel(root, dist)
	if relErr != nil || distRel == ".." || strings.HasPrefix(distRel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("dist directory must be inside the project root")
	}
	distDisp := filepath.ToSlash(distRel)
	if distDisp == "." {
		return nil, fmt.Errorf("dist directory must not be the project root")
	}

	// The mod version is a build input read from version.txt. A missing or
	// invalid version.txt must stop the build before it writes anything; the
	// builder never invents a version or falls back to a default.
	modVersion, err := LoadModVersion(root)
	if err != nil {
		return nil, fmt.Errorf("mod version: %w", err)
	}
	titleLogoAbs := TitleLogoPath(root, opt.TitleLogoPath)
	return &normalizedPatchOptions{
		PatchOptions: opt,
		projectRoot:  root,
		modVersion:   modVersion,
		outputAbs:    out,
		outputDisp:   disp,
		overlayAbs:   overlay,
		cacheAbs:     cache,
		cacheDisp:    cacheDisp,
		distAbs:      dist,
		distDisp:     distDisp,
		titleLogoAbs: titleLogoAbs,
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

func checkPatchDistLocation(root string, cfg Config, dist string) error {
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
	if dist == root {
		return fmt.Errorf("dist directory must not be the project root")
	}
	for label, base := range map[string]string{
		"translations":  cfg.TranslationsDir,
		"staged source": cfg.SourceRoot,
		"project .git":  filepath.Join(root, ".git"),
	} {
		if base == "" {
			continue
		}
		if inside(base, dist) {
			return fmt.Errorf("dist directory must not be inside %s", label)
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
		if !safePatchRel(man.Package.Path) {
			return nil, fmt.Errorf("existing manifest contains an unsafe package path: %q", man.Package.Path)
		}
		if strings.HasPrefix(man.Package.Path, patchDistDir+"/") {
			// Legacy build: the archive lived inside the per-edition tree and
			// is owned by that tree's previous manifest.
			st.owned[man.Package.Path] = true
		}
		// Current builds keep the archive in a shared dist directory outside
		// the output tree, so it is not an owned path here.
	}
	if man.ExeFS != nil {
		for _, p := range man.ExeFS.installPaths() {
			if !safePatchRel(p) {
				return nil, fmt.Errorf("existing manifest contains an unsafe exefs patch path: %q", p)
			}
			st.owned[p] = true
		}
		if man.ExeFS.Archive != nil && man.ExeFS.Archive.Path != "" {
			if !safePatchRel(man.ExeFS.Archive.Path) {
				return nil, fmt.Errorf("existing manifest contains an unsafe exefs archive path: %q", man.ExeFS.Archive.Path)
			}
			if strings.HasPrefix(man.ExeFS.Archive.Path, patchDistDir+"/") {
				st.owned[man.ExeFS.Archive.Path] = true
			}
		}
	}
	if man.RomFSVoice != nil {
		p := man.RomFSVoice.Path
		if !safePatchRel(p) || p != path.Join(man.ModRoot, voiceTableTarget) {
			return nil, fmt.Errorf("existing manifest contains an unsafe romfs voice path: %q", p)
		}
		st.owned[p] = true
	}
	if man.TitleLogo != nil {
		p := man.TitleLogo.Path
		if !safePatchRel(p) || p != path.Join(man.ModRoot, titleTextureModRelPath) {
			return nil, fmt.Errorf("existing manifest contains an unsafe title logo path: %q", p)
		}
		st.owned[p] = true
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
		ModVersion:      n.modVersion,
		OutputDir:       n.outputDisp,
		DistDir:         n.distDisp,
		TargetVersion:   n.TargetVersion,
		ProgramIDStatus: "UNKNOWN",
		Layout:          n.Layout,
		TitleID:         "UNKNOWN",
		TitleIDStatus:   "UNKNOWN",
	}
	rep.ZipName, err = PatchArchiveName(n.Edition, n.BuildVersion, n.modVersion, n.TargetVersion)
	if err != nil {
		rep.Errors = append(rep.Errors, "archive name: "+err.Error())
		return rep, nil
	}
	rep.ZipPath = path.Join(n.distDisp, rep.ZipName)
	if _, err := os.Stat(filepath.Join(n.distAbs, rep.ZipName)); err == nil {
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

	logo, err := InspectTitleLogo(n.Config, n.TitleLogoPath)
	if err != nil {
		rep.Errors = append(rep.Errors, "title logo: "+err.Error())
	} else if n.SkipTitleLogo {
		logo.Disabled = true
		rep.Warnings = append(rep.Warnings,
			"a title-screen plate is present at "+logo.Path+" but the replacement is disabled for this build")
	} else if logo.Error != "" {
		rep.Errors = append(rep.Errors, "title logo: "+logo.Error)
	}
	rep.TitleLogo = *logo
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

	// modVersion is the UNBURGER version read from version.txt. versionBank is
	// the bank whose cached bytes depend on it (empty when the title uses the
	// compatibility literal).
	modVersion  string
	versionBank string

	composition PatchComposition
	replace     map[string]map[int][]byte
	changedFile map[string]int

	officialRepairs int
	repairExamples  []string
	warnings        []string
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
		ModVersion:    n.modVersion,
		OutputDir:     n.outputDisp,
		DistDir:       n.distDisp,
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
	// Reconcile the canonical manifest with the working tree before reading
	// any record. A manual real_en edit therefore never needs a manual
	// manifest regeneration, and an immutable-source or overlay violation
	// fails the build before the manifest is replaced.
	emit(PatchProgress{Stage: "manifest", Detail: "detecting edited canonical shards"})
	syncRes, err := SyncCanonicalManifest(ctx, n.Config, corp, n.Edition, n.overlayAbs, func(p ManifestSyncProgress) {
		detail := p.Detail
		if p.Stage != "" {
			detail = p.Stage + ": " + p.Detail
		}
		emit(PatchProgress{Stage: "manifest", Done: p.Done, Total: p.Total, Detail: detail})
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return fail("canonical manifest sync: %v", err), nil
	}
	res.ManifestSyncStatus = syncRes.Status
	res.ManifestSyncChanged = syncRes.Changed
	res.ManifestSyncTouched = len(syncRes.Touched)
	res.ManifestSyncSHA = syncRes.ManifestSHA256
	if syncRes.Status != "PASS" {
		msg := "canonical manifest sync failed"
		if len(syncRes.Errors) > 0 {
			msg += ": " + strings.Join(firstErrors(syncRes.Errors, 5), "; ")
		}
		return fail("%s", msg), nil
	}
	res.Checks["manifest_sync"] = true
	res.Checks["manifest_schema"] = true
	if syncRes.Validation == nil || syncRes.Validation.Status != "PASS" {
		return fail("canonical manifest sync did not produce a passing strict validation"), nil
	}
	res.Checks["canonical_validation"] = true
	res.Checks["text_fidelity"] = syncRes.Validation.Checks["text_fidelity"]
	if !checkCtx() {
		return nil, ctx.Err()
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

	plan := &patchPlan{
		normalized:  n,
		manifest:    &man,
		manRawSHA:   shaBytes(manRaw),
		layout:      n.Layout,
		modRoot:     modRoot,
		inventory:   inv,
		invSHA:      inventoryDigest(inv),
		modVersion:  n.modVersion,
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
	repairs, repairExamples, err := repairStaleOfficialText(plan)
	if err != nil {
		return fail("repair canonical source text: %v", err), nil
	}
	plan.officialRepairs = repairs
	plan.repairExamples = repairExamples
	if repairs > 0 {
		plan.warnings = append(plan.warnings, fmt.Sprintf(
			"restored %d canonical jp/official_en values truncated at an embedded NUL from the authenticated source (%s); real_en was not modified",
			repairs, strings.Join(repairExamples, ", ")))
	}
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
	comp.OfficialTextRepairs = plan.officialRepairs
	res.Records = comp.Records
	res.Emitted = comp.Emitted
	res.Changed = comp.Changed
	res.Unchanged = comp.Unchanged
	res.NotEmitted = comp.NotEmitted
	res.RealEN = comp.RealEN
	res.OfficialEN = comp.OfficialEN
	res.Fallbacks = comp.Fallbacks
	res.Rejections = comp.Rejections
	res.Overrides = comp.Overrides
	res.Empty = comp.Empty
	res.OfficialRepair = comp.OfficialTextRepairs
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

	emit(PatchProgress{Stage: "romfs-voice", Detail: "rewriting the English voice path table to Japanese streams"})
	var voicePatch *VoiceTablePatch
	if !n.SkipVoiceRomFSPatch {
		var voiceData []byte
		voicePatch, voiceData, err = BuildVoiceRomFSTable(n.Config, modRoot)
		if err != nil {
			return fail("romfs voice table: %v", err), nil
		}
		voiceSHA := shaBytes(voiceData)
		built[voicePatch.Path] = &builtBank{
			file: PatchFile{
				Path:                   voicePatch.Path,
				Bank:                   "Sound",
				Format:                 "raw",
				Records:                0,
				ChangedRecords:         0,
				DecompressedSHA256:     voiceSHA,
				CompressedSHA256:       voiceSHA,
				CompressedSize:         int64(len(voiceData)),
				DecompressedSize:       len(voiceData),
				SourceCompressedSHA256: voicePatch.SourceSHA256,
			},
			encoded:  voiceData,
			compress: voiceData,
		}
		res.RomFSVoicePath = path.Join(n.outputDisp, filepath.ToSlash(voicePatch.Path))
		res.RomFSVoiceSHA = voiceSHA
		res.RomFSVoiceSize = int64(len(voiceData))
		res.RomFSVoiceMapped = voicePatch.Mapped
		res.RomFSVoiceUnmapped = voicePatch.Unmapped
		res.RomFSVoiceEntries = voicePatch.Entries
		res.Checks["romfs_voice_table"] = true
		if voicePatch.Unmapped > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"romfs voice table: %d English record(s) without a Japanese counterpart keep their original path (%s)",
				voicePatch.Unmapped, strings.Join(voicePatch.UnmappedExamples, ", ")))
		}
	}

	emit(PatchProgress{Stage: "title-logo", Detail: "importing the prepared title-screen plate"})
	var titleLogo *TitleLogoPatch
	titleLogoWritten := false
	if !n.SkipTitleLogo {
		logo, inspectErr := InspectTitleLogo(n.Config, n.TitleLogoPath)
		if inspectErr != nil {
			return fail("title logo: %v", inspectErr), nil
		}
		if logo.Present {
			if logo.Error != "" {
				return fail("title logo: %s", logo.Error), nil
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			var logoData []byte
			titleLogo, logoData, _, err = BuildTitleTexturePatch(ctx, n.Config, modRoot, n.titleLogoAbs, n.projectRoot, n.cacheAbs)
			if err != nil {
				return fail("title logo: %v", err), nil
			}
			if titleLogo.NoChange {
				titleLogo = nil
				titleLogoWritten = false
				res.Checks["title_logo_patch"] = true
				res.Warnings = append(res.Warnings,
					"title screen: the prepared plate reproduces the shipped texture exactly, so the shipped logo is kept and no texture overlay is published")
			} else {
				titleLogoWritten = true
				built[titleLogo.Path] = &builtBank{
					file: PatchFile{
						Path:                   titleLogo.Path,
						Bank:                   "Layout",
						Format:                 "raw",
						Records:                0,
						ChangedRecords:         0,
						DecompressedSHA256:     titleLogo.ArchiveSHA256,
						CompressedSHA256:       titleLogo.ArchiveSHA256,
						CompressedSize:         int64(len(logoData)),
						DecompressedSize:       int(len(logoData)),
						SourceCompressedSHA256: titleLogo.SourceArchiveSHA256,
					},
					encoded:  logoData,
					compress: logoData,
				}
				res.TitleLogoPath = path.Join(n.outputDisp, filepath.ToSlash(titleLogo.Path))
				res.TitleLogoSHA = titleLogo.ArchiveSHA256
				res.TitleLogoInputPath = titleLogo.InputPath
				res.TitleLogoInputSHA = titleLogo.InputSHA256
				res.TitleLogoArchive = titleLogo.ArchiveSHA256
				res.Checks["title_logo_patch"] = true
				res.TitleLogoCacheHit = titleLogo.CacheHit
				if titleLogo.CacheHit {
					res.CacheHits++
				} else {
					res.CacheMisses++
				}
				res.Warnings = append(res.Warnings, fmt.Sprintf(
					"title screen: %s replaced from %s (payload %s, %d of %d BC3 blocks re-encoded)",
					titleLogo.TargetTexture, titleLogo.InputPath, titleLogo.PayloadSHA256,
					titleLogo.EncodedBlocks, titleLogo.TotalBlocks))
			}
		}
	}

	if !titleLogoWritten {
		// Without a plate the shipped logo stays in place. A previous build may
		// have published the rebuilt texture archive in this same output tree;
		// because it is owned by the previous build's manifest and is not part
		// of this build's file set, publishPatch removes it with the other
		// stale owned files. Nothing here has to delete it by hand, and a stale
		// modified archive can never survive into the new tree or the new ZIP.
		if st != nil && st.owned[path.Join(modRoot, titleTextureModRelPath)] {
			res.Warnings = append(res.Warnings,
				"title screen: no prepared plate found, so the shipped logo is kept and the previously rebuilt texture archive is removed")
		}
	}

	emit(PatchProgress{Stage: "exefs", Detail: "authenticating exefs/main and building the voice-language patch"})
	var exefsPatch *ExeFSVoicePatch
	var exefsData, exefsZip []byte
	if !n.SkipVoiceExeFSPatch {
		exefsPatch, exefsData, err = buildVoiceExeFSPatchForBuild(n.Config, modRoot)
		if err != nil {
			return fail("exefs voice patch: %v", err), nil
		}
		exefsSHA := shaBytes(exefsData)
		built[exefsPatch.Path] = &builtBank{
			file: PatchFile{
				Path:                   exefsPatch.Path,
				Bank:                   "ExeFS",
				Format:                 "raw",
				Records:                0,
				ChangedRecords:         0,
				DecompressedSHA256:     exefsSHA,
				CompressedSHA256:       exefsSHA,
				CompressedSize:         int64(len(exefsData)),
				DecompressedSize:       len(exefsData),
				SourceCompressedSHA256: exefsPatch.SourceSHA,
			},
			encoded:  exefsData,
			compress: exefsData,
		}
	}

	var fpsPatch *ExeFSFPSPatch
	var fpsData, fpsZip []byte
	var fpsZipName, fpsIPSName string
	if n.BuildFPS {
		emit(PatchProgress{Stage: "fps60", Detail: "building the opt-in 60 Hz timing patch"})
		fpsPatch, fpsData, err = buildFPSExeFSPatchForBuild(n.Config)
		if err != nil {
			return fail("fps60 patch: %v", err), nil
		}
		if fpsPatch == nil || fpsPatch.FileName == "" ||
			path.Base(fpsPatch.FileName) != fpsPatch.FileName ||
			strings.ContainsAny(fpsPatch.FileName, `/\`) || strings.TrimSpace(fpsPatch.BuildID) == "" {
			return fail("fps60 patch: invalid delivery filename or build id"), nil
		}
		if got := shaBytes(fpsData); got != fps60ArtifactSHA256 {
			return fail("fps60 patch: artifact SHA-256 %s does not match the verified %s", got, fps60ArtifactSHA256), nil
		}
		fpsInstall := path.Join(patchFPSModRoot, "exefs", fpsPatch.FileName)
		fpsFiles := map[string][]byte{fpsInstall: fpsData}
		fpsZip, err = buildFileSetArchive(fpsFiles)
		if err != nil {
			return fail("fps60 package: %v", err), nil
		}
		if err := verifyFileSetArchive(fpsZip, fpsFiles); err != nil {
			return fail("fps60 package verification: %v", err), nil
		}
		fpsZipName, err = PatchFPSArchiveName(n.BuildVersion, n.modVersion, n.TargetVersion)
		if err != nil {
			return fail("fps60 archive name: %v", err), nil
		}
		fpsIPSName = PatchFPSIPSName(fpsPatch.BuildID)
		res.FPS60Path = path.Join(n.distDisp, fpsIPSName)
		res.FPS60SHA = shaBytes(fpsData)
		res.FPS60Size = int64(len(fpsData))
		res.FPS60ArchiveName = fpsZipName
		res.FPS60ArchivePath = path.Join(n.distDisp, fpsZipName)
		res.FPS60ArchiveSHA = shaBytes(fpsZip)
		res.FPS60ArchiveSize = int64(len(fpsZip))
		res.Checks["fps60_patch_verification"] = true
		res.Warnings = append(res.Warnings,
			"60 FPS timing patch included as a separate artifact; use it only with a 60 Hz present rate")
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

	emit(PatchProgress{Stage: "exefs", Detail: "authenticating exefs/main and building the voice-language patch"})
	if exefsPatch != nil {
		exefsZipName, err := PatchExeFSArchiveName(n.Edition, n.BuildVersion, n.modVersion, n.TargetVersion)
		if err != nil {
			return fail("exefs archive name: %v", err), nil
		}
		exefsZipRel := path.Join(n.distDisp, exefsZipName)
		exefsFiles := exefsPatch.fileSet(exefsData)
		exefsZip, err = buildFileSetArchive(exefsFiles)
		if err != nil {
			return fail("exefs package: %v", err), nil
		}
		if err := verifyFileSetArchive(exefsZip, exefsFiles); err != nil {
			return fail("exefs package verification: %v", err), nil
		}
		exefsPatch.Archive = &PatchPackage{
			Format:  "zip",
			Name:    exefsZipName,
			Path:    exefsZipRel,
			Root:    modRoot,
			SHA256:  shaBytes(exefsZip),
			Size:    int64(len(exefsZip)),
			Entries: len(exefsFiles),
		}
		res.ExeFSPath = path.Join(n.outputDisp, filepath.ToSlash(exefsPatch.Path))
		res.ExeFSInstall = append([]string(nil), exefsPatch.InstallPaths...)
		res.ExeFSSHA = exefsPatch.SHA256
		res.ExeFSSize = exefsPatch.Size
		res.ExeFSBuildID = exefsPatch.BuildID
		res.ExeFSArchiveName = exefsZipName
		res.ExeFSArchivePath = exefsZipRel
		res.ExeFSArchiveSHA = exefsPatch.Archive.SHA256
		res.ExeFSArchiveSize = exefsPatch.Archive.Size
		res.Checks["exefs_patch_verification"] = true
		res.Validation.PackageAssembled = true
	} else {
		res.Warnings = append(res.Warnings, "exefs voice patch disabled for this build context")
	}

	var pkg *PatchPackage
	var zipBytes []byte
	if len(built) > 0 {
		emit(PatchProgress{Stage: "package", Detail: "assembling the edition ZIP archive"})
		zipName, nameErr := PatchArchiveName(n.Edition, n.BuildVersion, n.modVersion, n.TargetVersion)
		if nameErr != nil {
			return fail("archive name: %v", nameErr), nil
		}
		zipRel := path.Join(n.distDisp, zipName)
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
		res.ZipPath = zipRel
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
		SchemaVersion:   1,
		Kind:            "fefw-patch",
		Label:           "TEST / INCOMPLETE",
		ReleaseReady:    false,
		ReleaseBlocked:  !comp.ReleaseReady(),
		ReleaseBlockers: comp.ReleaseBlockers(),
		Edition:         n.Edition,
		BuildVersion:    n.BuildVersion,
		ModVersion:      n.modVersion,
		TargetVersion:   n.TargetVersion,
		Layout:          n.Layout,
		ModRoot:         modRoot,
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
		ExeFS:                exefsPatch,
		RomFSVoice:           voicePatch,
		TitleLogo:            titleLogo,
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

	emit(PatchProgress{Stage: "write", Detail: "publishing mod tree, archives and manifest", Done: 0, Total: len(built)})
	if !checkCtx() {
		return nil, ctx.Err()
	}
	if pkg != nil && len(zipBytes) > 0 {
		reusedArchive, err := publishDistArchive(n.distAbs, pkg.Name, zipBytes)
		if err != nil {
			return fail("publish dist archive: %v", err), nil
		}
		res.ZipReused = reusedArchive
	}
	if exefsPatch != nil && exefsPatch.Archive != nil && len(exefsZip) > 0 {
		if _, err := publishDistArchive(n.distAbs, exefsPatch.Archive.Name, exefsZip); err != nil {
			return fail("publish dist exefs archive: %v", err), nil
		}
	} else {
		// A same-version build without undub must not leave the previous
		// exefs-patch delivery behind in the shared dist directory.
		staleName, nameErr := PatchExeFSArchiveName(n.Edition, n.BuildVersion, n.modVersion, n.TargetVersion)
		if nameErr != nil {
			return fail("remove stale dist exefs archive: %v", nameErr), nil
		}
		if err := removeDistArchive(n.distAbs, staleName); err != nil {
			return fail("remove stale dist exefs archive: %v", err), nil
		}
	}
	if fpsPatch != nil {
		if _, err := publishDistArchive(n.distAbs, fpsZipName, fpsZip); err != nil {
			return fail("publish dist fps archive: %v", err), nil
		}
		if _, err := publishDistArtifact(n.distAbs, fpsIPSName, fpsData, ".ips"); err != nil {
			return fail("publish dist fps ips: %v", err), nil
		}
	}
	if pkg == nil {
		staleName, nameErr := PatchArchiveName(n.Edition, n.BuildVersion, n.modVersion, n.TargetVersion)
		if nameErr != nil {
			return fail("remove stale dist archive: %v", nameErr), nil
		}
		if err := removeDistArchive(n.distAbs, staleName); err != nil {
			return fail("remove stale dist archive: %v", err), nil
		}
	}
	reused, stale, err := publishPatch(n.outputAbs, built, manBytes, st)
	if err != nil {
		return fail("publish: %v", err), nil
	}
	res.ReusedFiles = reused
	res.StaleRemoved = stale
	res.ManifestPath = path.Join(n.outputDisp, PatchManifestName)
	res.ManifestSHA = shaBytes(manBytes)
	res.Checks["atomic_output"] = true

	manifestDistName, err := PatchManifestDistName(n.Edition, n.BuildVersion, n.modVersion, n.TargetVersion)
	if err != nil {
		return fail("dist manifest name: %v", err), nil
	}
	if _, err := publishDistArtifact(n.distAbs, manifestDistName, manBytes, ".json"); err != nil {
		return fail("publish dist manifest copy: %v", err), nil
	}
	res.ManifestDistPath = path.Join(n.distDisp, manifestDistName)
	res.ManifestDistSHA = shaBytes(manBytes)

	emit(PatchProgress{Stage: "verify", Detail: "verifying published mod tree and archive"})
	if err := verifyPublishedPatch(n.outputAbs, n.distAbs, n.distDisp, manifest, built); err != nil {
		return fail("post-build verification: %v", err), nil
	}
	publishedManifest, err := os.ReadFile(filepath.Join(n.distAbs, manifestDistName))
	if err != nil {
		return fail("post-build manifest copy verification: %v", err), nil
	}
	if !bytes.Equal(publishedManifest, manBytes) {
		return fail("post-build manifest copy differs from the published build manifest"), nil
	}
	if fpsPatch != nil {
		publishedZip, err := os.ReadFile(filepath.Join(n.distAbs, fpsZipName))
		if err != nil {
			return fail("post-build fps archive verification: %v", err), nil
		}
		if !bytes.Equal(publishedZip, fpsZip) {
			return fail("post-build fps archive differs from the built plan"), nil
		}
		publishedIPS, err := os.ReadFile(filepath.Join(n.distAbs, fpsIPSName))
		if err != nil {
			return fail("post-build fps ips verification: %v", err), nil
		}
		if !bytes.Equal(publishedIPS, fpsData) {
			return fail("post-build fps ips differs from the built plan"), nil
		}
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
	exefsSHA := ""
	if m.ExeFS != nil {
		exefsSHA = m.ExeFS.SHA256
	}
	titleLogoArchives := ""
	if m.TitleLogo != nil {
		titleLogoArchives = m.TitleLogo.ArchiveSHA256 + "\x00" + m.TitleLogo.PayloadSHA256 + "\x00" + m.TitleLogo.InputSHA256
	}
	input := struct {
		Edition       EnglishEdition   `json:"edition"`
		BuildVersion  string           `json:"build_version"`
		ModVersion    string           `json:"mod_version"`
		TargetVersion string           `json:"target_version"`
		Layout        string           `json:"layout"`
		ModRoot       string           `json:"mod_root"`
		SourceSHA     string           `json:"source_manifest_sha256"`
		OverlaySHA    string           `json:"overlay_sha256"`
		InventorySHA  string           `json:"inventory_sha256"`
		Composition   PatchComposition `json:"composition"`
		Files         []PatchFile      `json:"files"`
		Package       *PatchPackage    `json:"package,omitempty"`
		ExeFSSHA      string           `json:"exefs_sha256,omitempty"`
		TitleLogo     string           `json:"title_logo_identity,omitempty"`
	}{
		Edition:       m.Edition,
		BuildVersion:  m.BuildVersion,
		ModVersion:    m.ModVersion,
		TargetVersion: m.TargetVersion,
		Layout:        m.Layout,
		ModRoot:       m.ModRoot,
		SourceSHA:     m.Source.ManifestSHA256,
		OverlaySHA:    m.Source.OverlaySHA256,
		InventorySHA:  m.Source.InventorySHA256,
		Composition:   m.Composition,
		Files:         m.Files,
		Package:       m.Package,
		ExeFSSHA:      exefsSHA,
		TitleLogo:     titleLogoArchives,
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

// repairStaleOfficialText replaces canonical jp/official_en values that an
// older importer truncated at the first embedded NUL. LMS control tags may
// contain NUL bytes in their parameter data; the authenticated source string is
// authoritative for these source-derived fields. real_en is never modified.
//
// The repair is explicit and counted; it is not a silent rewrite. If a
// canonical value is neither equal to the source nor a truncation prefix of it,
// the later fidelity validation fails closed.
func repairStaleOfficialText(plan *patchPlan) (int, []string, error) {
	var repairs int
	var examples []string
	repair := func(encoded *string, original []byte) (bool, error) {
		if encoded == nil {
			return false, nil
		}
		decoded, err := msbt.DecodeText(*encoded)
		if err != nil {
			// Leave the original validation error to fail closed with the
			// canonical record id attached.
			return false, nil
		}
		if bytes.Equal(decoded, original) {
			return false, nil
		}
		if !isNULTruncationPrefix(decoded, original) {
			return false, nil
		}
		full, _, err := msbt.EncodeText(original)
		if err != nil {
			return false, err
		}
		*encoded = full
		return true, nil
	}
	for i := range plan.records {
		rec := &plan.records[i]
		bank := plan.bankByName[rec.Source.Bank]
		if bank == nil {
			continue
		}
		idx := rec.Source.EntryIndex
		if idx < 0 {
			continue
		}
		repaired := false
		if bank.JP != nil && idx < len(bank.JP.File.TXT2.Strings) {
			ok, err := repair(rec.Text.JP, bank.JP.File.TXT2.Strings[idx])
			if err != nil {
				return repairs, examples, fmt.Errorf("%s: JP: %w", rec.RecordID, err)
			}
			repaired = repaired || ok
		}
		if bank.EN != nil && idx < len(bank.EN.File.TXT2.Strings) {
			ok, err := repair(rec.Text.OfficialEN, bank.EN.File.TXT2.Strings[idx])
			if err != nil {
				return repairs, examples, fmt.Errorf("%s: USen: %w", rec.RecordID, err)
			}
			repaired = repaired || ok
		}
		if repaired {
			repairs++
			if len(examples) < 5 {
				examples = append(examples, rec.RecordID)
			}
		}
	}
	byBank := map[string][]Record{}
	for _, rec := range plan.records {
		byBank[rec.Source.Bank] = append(byBank[rec.Source.Bank], rec)
	}
	plan.byBank = byBank
	return repairs, examples, nil
}

// isNULTruncationPrefix reports whether decoded is exactly the source prefix
// that ends at the first embedded NUL. A legacy NUL-terminated parser produced
// exactly this shape.
func isNULTruncationPrefix(decoded, original []byte) bool {
	if len(decoded) >= len(original) {
		return false
	}
	if !bytes.Equal(decoded, original[:len(decoded)]) {
		return false
	}
	return original[len(decoded)] == 0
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
		resolved, usedVersion, err := ResolveUnburgerTitleText(rec.RecordID, sel.Text, plan.modVersion)
		if err != nil {
			return comp, fmt.Errorf("%s: %w", rec.RecordID, err)
		}
		if usedVersion {
			plan.versionBank = rec.Source.Bank
		}
		sel.Text = resolved
		raw, err := msbt.DecodeText(sel.Text)
		if err != nil {
			return comp, fmt.Errorf("%s: effective text: %w", rec.RecordID, err)
		}
		// Embedded NUL bytes are legal inside LMS control-tag parameters and
		// are delimited by the TXT2 offset table, not by the first NUL.
		if err := msbt.ValidateTextBytes(raw); err != nil {
			return comp, fmt.Errorf("%s: effective text: %w", rec.RecordID, err)
		}
		bank := plan.bankByName[rec.Source.Bank]
		idx := rec.Source.EntryIndex
		original := bank.EN.File.TXT2.Strings[idx]
		changed := !bytes.Equal(raw, original)
		if changed && rec.Text.OfficialEN != nil {
			if err := checkReplacementSafety(rec, sel.Text, *rec.Text.OfficialEN); err != nil {
				// The record is not dropped: the authenticated official slot is
				// retained. A non-null real_en that fails the guard is an explicit
				// rejection that blocks release readiness; it is never reported as
				// an intentional fallback.
				if sel.Source == EffectiveFromOfficialEN {
					comp.Fallbacks++
					plan.warnings = append(plan.warnings, fmt.Sprintf("%s: %v; retained official_en", rec.RecordID, err))
				} else {
					comp.Rejections++
					msg := fmt.Sprintf("%s: %v", rec.RecordID, err)
					if len(comp.RejectedExamples) < 50 {
						comp.RejectedExamples = append(comp.RejectedExamples, msg)
					}
					plan.warnings = append(plan.warnings, msg+"; retained official_en and blocked release-ready")
				}
				continue
			}
		}
		// Count the source that actually reaches the output. A rejected record is
		// counted only in Rejections, so RealEN+OfficialEN+Rejections equals Emitted.
		if sel.Text == "" {
			comp.Empty++
		}
		switch sel.Source {
		case EffectiveFromOverride:
			comp.Overrides++
			comp.RealEN++
		case EffectiveFromRealEN:
			comp.RealEN++
		case EffectiveFromOfficialEN:
			comp.OfficialEN++
		}
		if !changed {
			comp.Unchanged++
			continue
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

		// The version read from version.txt participates in the cache key only
		// for the bank that actually substitutes the title placeholder. A
		// version change therefore rebuilds the affected System bank and leaves
		// unrelated banks cached.
		modVersionKey := ""
		if plan.versionBank == bankName {
			modVersionKey = plan.modVersion
		}
		cacheKey := patchBankCacheKey(patchCacheVersion, modVersionKey, bank.EN.AssetPath, bank.EN.CompressedSHA, replace)
		cachePath := filepath.Join(plan.normalized.cacheAbs, cacheKey+".msbt.zst")
		if compressed, encoded, parsed, ok := readValidatedBankCache(cachePath, bank.EN.File, replace); ok {
			out[rel] = &builtBank{
				file: PatchFile{
					Path:                   rel,
					Bank:                   bankName,
					Format:                 "msbt.zst",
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
				Format:                 "msbt.zst",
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

func patchBankCacheKey(version, modVersion, assetPath, sourceSHA string, replace map[int][]byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\n", version, modVersion, assetPath, sourceSHA)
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

func publishPatch(out string, built map[string]*builtBank, manifestBytes []byte, st *patchOutputState) (reused int, stale int, err error) {
	paths := make([]string, 0, len(built))
	for p := range built {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	if err := os.MkdirAll(out, 0o755); err != nil {
		return 0, 0, err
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
			return reused, 0, fmt.Errorf("%s: %w", p, err)
		}
		if ok {
			reused++
		} else if !existed {
			newFiles = append(newFiles, p)
		}
	}
	if st != nil && st.manifest != nil {
		keep := map[string]bool{PatchManifestName: true}
		for _, f := range built {
			keep[f.file.Path] = true
		}
		for owned := range st.owned {
			if keep[owned] {
				continue
			}
			if err := os.Remove(filepath.Join(out, filepath.FromSlash(owned))); err != nil && !os.IsNotExist(err) {
				cleanupNew()
				return reused, stale, fmt.Errorf("remove stale %s: %w", owned, err)
			}
			stale++
		}
		pruneEmptyPatchDirs(out)
	}
	// The manifest is the publication point and is always replaced after every
	// bank file and stale owned file. Archives are published separately in the
	// shared dist directory before this point.
	if _, err := writePatchFile(filepath.Join(out, PatchManifestName), manifestBytes); err != nil {
		cleanupNew()
		return reused, stale, fmt.Errorf("%s: %w", PatchManifestName, err)
	}
	return reused, stale, nil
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

// publishDistArchive writes one generated ZIP to the shared dist directory.
// Only FEFW-generated archive names are accepted so an unexpected path can
// never overwrite an unrelated file. The write is atomic and byte-identical
// reruns are reported as reused.
func publishDistArchive(distAbs, name string, data []byte) (reused bool, err error) {
	return publishDistArtifact(distAbs, name, data, ".zip")
}

// publishDistArtifact writes one generated final deliverable (ZIP, IPS or JSON
// manifest copy) to the shared dist directory. Every generated name starts
// with FEFW-UNBURGER- and the caller fixes the expected suffix. The write is
// atomic and byte-identical reruns are reported as reused.
func publishDistArtifact(distAbs, name string, data []byte, suffix string) (reused bool, err error) {
	name = strings.TrimSpace(name)
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return false, fmt.Errorf("unsafe dist artifact name %q", name)
	}
	if !strings.HasPrefix(name, "FEFW-UNBURGER-") || !strings.HasSuffix(name, suffix) {
		return false, fmt.Errorf("unexpected dist artifact name %q", name)
	}
	if err := os.MkdirAll(distAbs, 0o755); err != nil {
		return false, err
	}
	full := filepath.Join(distAbs, name)
	if info, statErr := os.Lstat(full); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, fmt.Errorf("dist artifact target %s is not a regular file", name)
		}
	} else if !os.IsNotExist(statErr) {
		return false, statErr
	}
	return writePatchFile(full, data)
}

// removeDistArchive removes one generated archive from the shared dist
// directory. Only FEFW-generated names are accepted, and a symlink or
// non-regular target is rejected instead of followed.
func removeDistArchive(distAbs, name string) error {
	return removeDistArtifact(distAbs, name, ".zip")
}

func removeDistArtifact(distAbs, name, suffix string) error {
	name = strings.TrimSpace(name)
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("unsafe dist artifact name %q", name)
	}
	if !strings.HasPrefix(name, "FEFW-UNBURGER-") || !strings.HasSuffix(name, suffix) {
		return fmt.Errorf("unexpected dist artifact name %q", name)
	}
	full := filepath.Join(distAbs, name)
	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("dist artifact target %s is not a regular file", name)
	}
	return os.Remove(full)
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

func verifyPublishedPatch(out, distAbs, distDisp string, manifest *PatchManifest, built map[string]*builtBank) error {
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
	if onDisk.TargetVersion != manifest.TargetVersion {
		return fmt.Errorf("manifest target version changed")
	}
	if onDisk.ModVersion != manifest.ModVersion {
		return fmt.Errorf("manifest mod version changed")
	}
	if onDisk.Source.GameVersion != manifest.Source.GameVersion {
		return fmt.Errorf("manifest game version changed")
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
		switch f.Format {
		case "raw":
			if !isRawModPath(manifest.ModRoot, f.Path) {
				return fmt.Errorf("%s: raw file is outside the known mod paths", f.Path)
			}
			if int64(len(data)) != f.CompressedSize || len(data) != f.DecompressedSize {
				return fmt.Errorf("%s: raw file size mismatch", f.Path)
			}
			if f.DecompressedSHA256 != f.CompressedSHA256 {
				return fmt.Errorf("%s: raw file hashes differ", f.Path)
			}
		case "", "msbt.zst":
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
		default:
			return fmt.Errorf("%s: unknown file format %q", f.Path, f.Format)
		}
	}
	if manifest.Package != nil {
		pkg := manifest.Package
		if !safePatchRel(pkg.Path) || !strings.HasPrefix(pkg.Path, distDisp+"/") {
			return fmt.Errorf("unsafe package path %q", pkg.Path)
		}
		data, err := os.ReadFile(filepath.Join(distAbs, filepath.Base(pkg.Path)))
		if err != nil {
			return fmt.Errorf("package archive: %w", err)
		}
		if shaBytes(data) != pkg.SHA256 || int64(len(data)) != pkg.Size {
			return fmt.Errorf("package archive hash or size mismatch")
		}
		if err := verifyPatchArchive(data, manifest.ModRoot, built); err != nil {
			return fmt.Errorf("package archive: %w", err)
		}
		if err := verifyArchiveMatchesManifest(data, manifest); err != nil {
			return fmt.Errorf("package archive: %w", err)
		}
	}
	if manifest.ExeFS != nil {
		exefs := manifest.ExeFS
		if exefs.BuildID != voiceExeFSBuildID || exefs.SourceSHA != voiceExeFSSourceSHA256 {
			return fmt.Errorf("exefs patch identity mismatch")
		}
		wantPatch := buildVoiceExeFSIPS(voiceExeFSReplacements)
		paths := exefs.installPaths()
		if len(paths) != 1 {
			return fmt.Errorf("exefs patch must be delivered at exactly one path inside the mod folder")
		}
		wantPath := voiceExeFSInstallPath(manifest.ModRoot, exefs.BuildID)
		if paths[0] != wantPath {
			return fmt.Errorf("exefs patch path %q, want %q (the mod folder's exefs layer)", paths[0], wantPath)
		}
		if top := strings.SplitN(paths[0], "/", 2)[0]; top == "atmosphere" || top == "ns2jb-modloader" {
			return fmt.Errorf("exefs patch must not use a detached loader root: %q", paths[0])
		}
		files := make(map[string][]byte, len(paths))
		for _, p := range paths {
			if !safePatchRel(p) {
				return fmt.Errorf("unsafe exefs patch path %q", p)
			}
			if !strings.HasPrefix(p, manifest.ModRoot+"/"+voiceExeFSDir+"/") {
				return fmt.Errorf("exefs patch %q is not inside the mod folder's %s directory", p, voiceExeFSDir)
			}
			expected[p] = true
			data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(p)))
			if err != nil {
				return err
			}
			if shaBytes(data) != exefs.SHA256 || int64(len(data)) != exefs.Size {
				return fmt.Errorf("exefs patch hash or size mismatch at %s", p)
			}
			if !bytes.Equal(data, wantPatch) {
				return fmt.Errorf("exefs patch bytes differ from the deterministic plan at %s", p)
			}
			files[p] = wantPatch
		}
		if exefs.Archive == nil || exefs.Archive.Path == "" {
			return fmt.Errorf("manifest has no exefs package")
		}
		if !safePatchRel(exefs.Archive.Path) || !strings.HasPrefix(exefs.Archive.Path, distDisp+"/") {
			return fmt.Errorf("unsafe exefs package path %q", exefs.Archive.Path)
		}
		exefsZip, err := os.ReadFile(filepath.Join(distAbs, filepath.Base(exefs.Archive.Path)))
		if err != nil {
			return err
		}
		if shaBytes(exefsZip) != exefs.Archive.SHA256 || int64(len(exefsZip)) != exefs.Archive.Size {
			return fmt.Errorf("exefs package archive hash or size mismatch")
		}
		if exefs.Archive.Entries != len(files) {
			return fmt.Errorf("exefs package entry count mismatch")
		}
		if err := verifyFileSetArchive(exefsZip, files); err != nil {
			return fmt.Errorf("exefs package archive: %w", err)
		}
	}
	if manifest.RomFSVoice != nil {
		voice := manifest.RomFSVoice
		if voice.Format != voiceTableFormat || voice.SourceSHA256 != voiceTableENSHA256 ||
			voice.JapaneseSourceSHA256 != voiceTableJPSHA256 {
			return fmt.Errorf("romfs voice table identity mismatch")
		}
		wantPath := path.Join(manifest.ModRoot, voiceTableTarget)
		if voice.Path != wantPath {
			return fmt.Errorf("romfs voice table path %q, want %q", voice.Path, wantPath)
		}
		if top := strings.SplitN(voice.Path, "/", 2)[0]; top == "atmosphere" || top == "ns2jb-modloader" {
			return fmt.Errorf("romfs voice table must not use a detached loader root: %q", voice.Path)
		}
		expected[voice.Path] = true
		data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(voice.Path)))
		if err != nil {
			return err
		}
		if shaBytes(data) != voice.SHA256 || int64(len(data)) != voice.Size {
			return fmt.Errorf("romfs voice table hash or size mismatch")
		}
		b, ok := built[voice.Path]
		if !ok || !bytes.Equal(data, b.compress) {
			return fmt.Errorf("romfs voice table bytes differ from the built plan")
		}
		parsed, err := parseVoiceTable(xorVoiceTable(data))
		if err != nil {
			return fmt.Errorf("romfs voice table parse: %w", err)
		}
		if len(parsed) != voice.Entries {
			return fmt.Errorf("romfs voice table entry count %d != manifest %d", len(parsed), voice.Entries)
		}
		jpPaths := 0
		logical := xorVoiceTable(data)
		for _, e := range parsed {
			if bytes.HasPrefix(logical[e.pathFrom:e.pathTo], []byte("stream/V_JP/")) {
				jpPaths++
			}
		}
		if jpPaths != voice.Mapped {
			return fmt.Errorf("romfs voice table Japanese path count %d != manifest %d", jpPaths, voice.Mapped)
		}
		if voice.Mapped+voice.Unmapped != voice.Entries {
			return fmt.Errorf("romfs voice table mapped+unmapped does not equal entries")
		}
	}
	for _, f := range manifest.Files {
		if f.Format != "raw" {
			continue
		}
		described := false
		if manifest.RomFSVoice != nil && f.Path == manifest.RomFSVoice.Path {
			described = true
		}
		if manifest.TitleLogo != nil && f.Path == manifest.TitleLogo.Path {
			described = true
		}
		if manifest.ExeFS != nil {
			for _, p := range manifest.ExeFS.installPaths() {
				if f.Path == p {
					described = true
					break
				}
			}
		}
		if !described {
			return fmt.Errorf("raw file %s is not described by romfs_voice, title_logo or exefs_patch", f.Path)
		}
	}
	if manifest.TitleLogo != nil {
		logo := manifest.TitleLogo
		if logo.Format != titleLogoCacheVersion {
			return fmt.Errorf("title logo format mismatch")
		}
		wantPath := path.Join(manifest.ModRoot, titleTextureModRelPath)
		if logo.Path != wantPath {
			return fmt.Errorf("title logo path %q, want %q", logo.Path, wantPath)
		}
		if top := strings.SplitN(logo.Path, "/", 2)[0]; top == "atmosphere" || top == "ns2jb-modloader" {
			return fmt.Errorf("title logo must not use a detached loader root: %q", logo.Path)
		}
		expected[logo.Path] = true
		data, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(logo.Path)))
		if err != nil {
			return err
		}
		if shaBytes(data) != logo.ArchiveSHA256 || int64(len(data)) != logo.ArchiveSize {
			return fmt.Errorf("title texture archive hash or size mismatch")
		}
		b, ok := built[logo.Path]
		if !ok || !bytes.Equal(data, b.compress) {
			return fmt.Errorf("title texture archive bytes differ from the built plan")
		}
		if _, _, err := verifyTitleLogoArchive(data, logo); err != nil {
			return fmt.Errorf("title texture archive: %w", err)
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
		if hasDetachedLoaderPrefix(rel) {
			return fmt.Errorf("output contains a detached loader path: %s", rel)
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
