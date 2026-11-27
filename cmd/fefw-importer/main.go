// Command fefw-importer is the offline technical adapter for the Fire Emblem:
// Myriad Purples, a Thousand Crimsons message corpus. It never translates,
// never edits natural English and never writes to the immutable source tree.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"fefw/internal/importer"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfg := importer.DefaultConfig()
	fs.StringVar(&cfg.ProjectRoot, "project-root", ".", "project root (default: current directory)")
	fs.StringVar(&cfg.SourceRoot, "source-root", cfg.SourceRoot, "private staged source root (relative)")
	fs.StringVar(&cfg.TranslationsDir, "translations", cfg.TranslationsDir, "canonical translations root")
	fs.StringVar(&cfg.EvidenceDir, "evidence", cfg.EvidenceDir, "private evidence output directory")
	fs.StringVar(&cfg.ReportsDir, "reports", cfg.ReportsDir, "private reports output directory")
	fs.StringVar(&cfg.WorkDir, "work", cfg.WorkDir, "private work directory")
	dryRun := fs.Bool("dry-run", false, "compute and print but write nothing")
	recompress := fs.Bool("recompress", false, "verify zstd recompression of every encoded bank")
	overwrite := fs.Bool("overwrite-unreviewed", false, "allow replacing existing all-UNREVIEWED shards")
	skipRT := fs.Bool("skip-roundtrip", false, "skip the all-bank roundtrip proof (not recommended)")
	freshImport := fs.Bool("fresh-import", false, "validate as a fresh source import: reject reviewed records and non-null real_en")
	edition := fs.String("edition", string(importer.EditionHonorifics), "patch edition: honorifics or no-honorifics")
	patchOut := fs.String("output", "", "patch output directory (default: .local/work/patch-build/<edition>)")
	patchDist := fs.String("dist", importer.DefaultPatchDistDir(cfg), "final archive directory (default: .local/dist)")
	patchOverlay := fs.String("overlay", "", "no-honorifics overlay path (default: translations/variants/no-honorifics.json)")
	patchLayout := fs.String("layout", importer.PatchLayoutLayeredFS, "patch layout: layeredfs or atmosphere")
	buildVersion := fs.String("build-version", importer.DefaultPatchVersion, "patch build version")
	targetVersion := fs.String("target-version", "UNKNOWN", "recorded target game version (never inferred)")
	noUndub := fs.Bool("no-undub", false, "build without the default Japanese-voice (undub) exefs and romfs patches")
	fps := fs.Bool("fps", false, "opt in: also build the separate 60 FPS timing IPS and FPS archive (default off)")
	titleLogo := fs.String("title-logo", "", "title-screen plate PNG (default: "+importer.TitleLogoInputRelPath+"); missing file keeps the shipped logo")
	noTitleLogo := fs.Bool("no-title-logo", false, "ignore a present title-screen plate and keep the shipped logo")
	_ = fs.Parse(os.Args[2:])
	cfg.DryRun = *dryRun
	cfg.Recompress = *recompress
	if cfg.ProjectRoot != "." && cfg.ProjectRoot != "" {
		if err := os.Chdir(cfg.ProjectRoot); err != nil {
			fatal(err)
		}
		cfg.ProjectRoot = "."
	}

	switch cmd {
	case "inventory":
		runInventory(cfg)
	case "roundtrip":
		runRoundtrip(cfg)
	case "import":
		runImport(cfg, *overwrite, *skipRT)
	case "all":
		runImport(cfg, *overwrite, *skipRT)
	case "validate":
		runValidate(cfg, *freshImport)
	case "patch":
		runPatch(cfg, *edition, *patchOut, *patchDist, *patchOverlay, *patchLayout, *buildVersion, *targetVersion, *noUndub, *fps, *titleLogo, *noTitleLogo)
	case "consumer-map":
		if err := importer.WriteRuntimeConsumerMap(cfg); err != nil {
			fatal(err)
		}
		fmt.Println("wrote RUNTIME_CONSUMER_MAP.json (UNKNOWN_NOT_TESTED)")
	case "hash":
		runHash(fs.Args())
	case "doctor":
		runDoctor(cfg)
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `fefw-importer — offline lossless message importer

usage: fefw-importer <command> [flags]

commands:
  inventory    hash and classify staged sources; write private ledger
  roundtrip    parse and re-encode every JP/US EN bank; prove byte-exactness
  import       build canonical shards and manifest (use --dry-run first)
  all          inventory + roundtrip + import + private reports
  validate     validate shard schema, manifest, IDs and text fidelity
  patch        synchronize the canonical manifest, then build one edition
               (final archives are written directly to .local/dist; pass
               --fps to add the separate opt-in 60 FPS IPS and FPS archive)
               The title-screen plate PNG tracked at
               assets/title-logo/Title_TitleLogo_USen.png (1400x560 RGBA) is
               imported automatically when present; override with
               --title-logo PATH, or --no-title-logo to keep the shipped logo.
  consumer-map write RUNTIME_CONSUMER_MAP.json (UNKNOWN_NOT_TESTED)
  hash <path>  print SHA-256 and size for files/directories
  doctor       report local toolchain and source presence

The tool never writes to .local/_incoming, never translates Japanese and
never edits natural English.`)
}

func runInventory(cfg importer.Config) {
	inv, err := importer.Inventory(cfg)
	if err != nil {
		fatal(err)
	}
	if !cfg.DryRun {
		if err := importer.WriteLedger(cfg, inv, nil); err != nil {
			fatal(err)
		}
		if err := writeReport(cfg, "inventory.json", inv); err != nil {
			fatal(err)
		}
	}
	fmt.Printf("source files: %d (%d bytes)\n", inv.FileCount, inv.TotalBytes)
	for _, k := range sortedKeys(inv.Counts) {
		fmt.Printf("  %-16s %d\n", k, inv.Counts[k])
	}
	fmt.Printf("program_id: %s (%s)\n", inv.Identity.ProgramID, inv.Identity.ProgramSource)
	fmt.Printf("title_id: %s  version: %s  region: %s\n", inv.Identity.TitleID, inv.Identity.Version, inv.Identity.Region)
	fmt.Printf("presence: %v\n", inv.Presence)
}

func runRoundtrip(cfg importer.Config) {
	inv, err := importer.Inventory(cfg)
	if err != nil {
		fatal(err)
	}
	if led, err := importer.LoadLedger(cfg); err == nil {
		if err := importer.VerifyLedger(inv, led); err != nil {
			fatal(err)
		}
	}
	corp, err := importer.LoadCorpus(cfg)
	if err != nil {
		fatal(err)
	}
	rt, err := importer.Roundtrip(cfg, corp)
	if err != nil {
		fatal(err)
	}
	if !cfg.DryRun {
		if err := writeReport(cfg, "roundtrip_report.json", rt); err != nil {
			fatal(err)
		}
		if err := importer.WriteLedger(cfg, inv, rt); err != nil {
			fatal(err)
		}
	}
	fmt.Printf("roundtrip: %s  banks: %d  byte-exact: %d  token-fidelity: %d  non-text: %d  failures: %d\n",
		rt.Status, rt.Summary.Banks, rt.Summary.ByteExact, rt.Summary.TokenOK, rt.Summary.NonTextOK, rt.Summary.Failures)
	for _, b := range rt.Banks {
		if !b.ByteExact || !b.TokenFidelity || !b.NonTextUnchanged || b.Error != "" {
			fmt.Printf("  FAIL %s/%s byte=%v token=%v nontext=%v err=%s\n", b.Locale, b.Bank, b.ByteExact, b.TokenFidelity, b.NonTextUnchanged, b.Error)
		}
	}
}

func runImport(cfg importer.Config, overwrite, skipRT bool) {
	inv, err := importer.Inventory(cfg)
	if err != nil {
		fatal(err)
	}
	if led, err := importer.LoadLedger(cfg); err == nil {
		if err := importer.VerifyLedger(inv, led); err != nil {
			fatal(err)
		}
	}
	corp, err := importer.LoadCorpus(cfg)
	if err != nil {
		fatal(err)
	}
	var rt *importer.RoundtripReport
	if !skipRT {
		rt, err = importer.Roundtrip(cfg, corp)
		if err != nil {
			fatal(err)
		}
		if rt.Status != "PASS_ALL_BANKS" {
			fmt.Fprintf(os.Stderr, "roundtrip is not PASS: %s (%d failures)\n", rt.Status, rt.Summary.Failures)
			if !cfg.DryRun {
				fatal(fmt.Errorf("refusing to import before every bank round-trips byte-exactly"))
			}
		}
	}
	res, err := importer.Build(corp)
	if err != nil {
		fatal(err)
	}
	written, err := importer.WriteImport(cfg, res, importer.WriteOptions{DryRun: cfg.DryRun, OverwriteUnreviewed: overwrite})
	if err != nil {
		fatal(err)
	}
	if !cfg.DryRun {
		// A source import must leave every record UNREVIEWED with a null
		// real_en. This guard is deliberately strict; routine validation is a
		// separate contract that accepts an edited tree.
		vrep, err := importer.ValidateFreshImport(cfg, corp)
		if err != nil {
			fatal(err)
		}
		if vrep.Status != "PASS" {
			fatal(fmt.Errorf("fresh import validation failed: %v", vrep.Errors))
		}
		if err := importer.WriteManifestAndReports(cfg, res, rt, inv, corp); err != nil {
			fatal(err)
		}
		if rt != nil {
			if err := importer.WriteLedger(cfg, inv, rt); err != nil {
				fatal(err)
			}
		}
		if err := importer.WriteRuntimeConsumerMap(cfg); err != nil {
			fatal(err)
		}
	}
	fmt.Printf("shards: %d  records: %d  jp: %d  official_en: %d  real_en: %d\n",
		res.Manifest.Counts.Files, res.Manifest.Counts.Records, res.Manifest.Counts.JP, res.Manifest.Counts.OfficialEN, res.Manifest.Counts.RealEN)
	fmt.Printf("alignment: aligned=%d jp_only=%d en_only=%d both_empty=%d\n",
		res.Totals.Aligned, res.Totals.JPOnly, res.Totals.ENOnly, res.Totals.BothEmpty)
	fmt.Printf("usage: asset_referenced=%d unverified=%d  speaker: candidate=%d unknown=%d\n",
		res.Totals.UsageAssetReferenced, res.Totals.UsageUnverified, res.Totals.SpeakerCandidate, res.Totals.SpeakerUnknown)
	fmt.Printf("manifest sha256: %s\n", shaBytes(res.ManifestBytes))
	fmt.Printf("dry-run: %v  shards considered: %d\n", cfg.DryRun, len(written))
	if cfg.DryRun {
		for _, p := range written {
			fmt.Printf("  would write translations/%s (%d bytes)\n", p, len(res.Shards[p]))
		}
	}
}

func runValidate(cfg importer.Config, freshImport bool) {
	corp, err := importer.LoadCorpus(cfg)
	if err != nil {
		fatal(err)
	}
	var rep *importer.ValidationReport
	if freshImport {
		rep, err = importer.ValidateFreshImport(cfg, corp)
	} else {
		rep, err = importer.ValidateOutput(cfg, corp)
	}
	if err != nil {
		fatal(err)
	}
	if !cfg.DryRun {
		if err := writeReport(cfg, "validation_report.json", rep); err != nil {
			fatal(err)
		}
	}
	fmt.Printf("validation: %s  shards=%d records=%d jp=%d official_en=%d real_en=%d\n",
		rep.Status, rep.Counts["shards"], rep.Counts["records"], rep.Counts["jp"], rep.Counts["official_en"], rep.Counts["real_en"])
	fmt.Printf("checks: %v\n", rep.Checks)
	for _, e := range rep.Errors {
		fmt.Println("  ERROR:", e)
	}
	if rep.Status != "PASS" {
		os.Exit(1)
	}
}

func runPatch(cfg importer.Config, edition, outDir, distDir, overlay, layout, buildVersion, targetVersion string, noUndub, fps bool, titleLogo string, noTitleLogo bool) {
	opt := importer.PatchOptions{
		Config:        cfg,
		Edition:       importer.EnglishEdition(edition),
		OutputDir:     outDir,
		DistDir:       distDir,
		OverlayPath:   overlay,
		Layout:        layout,
		BuildVersion:  buildVersion,
		TargetVersion: targetVersion,
		NoUndub:       noUndub,
		BuildFPS:      fps,
		TitleLogoPath: titleLogo,
		SkipTitleLogo: noTitleLogo,
	}
	if cfg.DryRun {
		pre, err := importer.PatchPreflight(opt)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("patch preflight: edition=%s output=%s dist=%s mod_root=%s sources=%t ledger=%t overlay=%t\n",
			pre.Edition, pre.OutputDir, pre.DistDir, pre.ModRoot, pre.SourcesStaged, pre.LedgerPresent, pre.OverlayPresent)
		if pre.TitleLogo.Present {
			state := "valid"
			if pre.TitleLogo.Error != "" {
				state = "INVALID: " + pre.TitleLogo.Error
			} else if pre.TitleLogo.Disabled {
				state = "present but disabled by --no-title-logo"
			}
			fmt.Printf("title logo: %s %dx%d %s (%s)\n", pre.TitleLogo.Path, pre.TitleLogo.Width, pre.TitleLogo.Height, pre.TitleLogo.SHA256, state)
		} else {
			fmt.Printf("title logo: no plate at %s; the shipped logo is kept\n", pre.TitleLogo.Path)
		}
		if pre.ZipPath != "" {
			fmt.Printf("patch archive: %s\n", pre.ZipPath)
		}
		for _, e := range pre.Errors {
			fmt.Println("  ERROR:", e)
		}
		for _, w := range pre.Warnings {
			fmt.Println("  WARNING:", w)
		}
		if pre.HasBlockingError() {
			os.Exit(1)
		}
		return
	}
	lastStage := ""
	res, err := importer.BuildPatch(context.Background(), opt, func(p importer.PatchProgress) {
		if p.Stage != lastStage || p.Stage == "manifest" {
			if p.Detail != "" {
				fmt.Printf("[%s] %s\n", p.Stage, p.Detail)
			} else {
				fmt.Printf("[%s]\n", p.Stage)
			}
			lastStage = p.Stage
		}
	})
	if err != nil {
		fatal(err)
	}
	if res == nil {
		fatal(fmt.Errorf("patch build returned no result"))
	}
	fmt.Printf("patch: %s  edition=%s  output=%s\n", res.Status, res.Edition, res.OutputDir)
	fmt.Printf("mod version: %s\n", res.ModVersion)
	fmt.Printf("dist: %s\n", res.DistDir)
	fmt.Printf("manifest: %s (%s)\n", res.ManifestPath, res.ManifestSHA)
	if res.ZipPath != "" {
		fmt.Printf("deliverable: %s (%s, %d bytes)\n", res.ZipPath, res.ZipSHA, res.ZipSize)
	}
	if res.ExeFSArchivePath != "" {
		fmt.Printf("deliverable: %s (%s, %d bytes)\n", res.ExeFSArchivePath, res.ExeFSArchiveSHA, res.ExeFSArchiveSize)
	}
	if res.ManifestDistPath != "" {
		fmt.Printf("deliverable: %s (%s)\n", res.ManifestDistPath, res.ManifestDistSHA)
	}
	if res.FPS60ArchivePath != "" {
		fmt.Printf("deliverable: %s (%s, %d bytes)\n", res.FPS60ArchivePath, res.FPS60ArchiveSHA, res.FPS60ArchiveSize)
	}
	if res.FPS60Path != "" {
		fmt.Printf("deliverable: %s (%s, %d bytes)\n", res.FPS60Path, res.FPS60SHA, res.FPS60Size)
	}
	if res.TitleLogoPath != "" {
		fmt.Printf("title screen: %s (%s)\n", res.TitleLogoPath, res.TitleLogoSHA)
		fmt.Printf("title screen plate: %s (%s)\n", res.TitleLogoInputPath, res.TitleLogoInputSHA)
	} else {
		fmt.Printf("title screen: shipped logo kept (no prepared plate)\n")
	}
	if res.ExeFSPath == "" {
		fmt.Printf("undub: disabled for this build\n")
	} else {
		fmt.Printf("undub: %s (build %s)\n", res.ExeFSPath, res.ExeFSBuildID)
	}
	fmt.Printf("manifest sync: %s changed=%t touched=%d sha=%s\n",
		res.ManifestSyncStatus, res.ManifestSyncChanged, res.ManifestSyncTouched, res.ManifestSyncSHA)
	fmt.Printf("records: %d composed  %d changed  %d unchanged  %d not emitted\n",
		res.Records, res.Changed, res.Unchanged, res.NotEmitted)
	fmt.Printf("files: %d written  %d reused  %d stale removed\n", res.Files, res.ReusedFiles, res.StaleRemoved)
	if res.ExeFSPath != "" {
		fmt.Printf("exefs: %s (%s, %d bytes, build %s)\n", res.ExeFSPath, res.ExeFSSHA, res.ExeFSSize, res.ExeFSBuildID)
		fmt.Printf("exefs archive: %s (%s)\n", res.ExeFSArchivePath, res.ExeFSArchiveSHA)
	} else {
		fmt.Printf("exefs: disabled\n")
	}
	if res.RomFSVoicePath != "" {
		fmt.Printf("romfs voice: %s (%s, %d bytes, %d/%d mapped)\n",
			res.RomFSVoicePath, res.RomFSVoiceSHA, res.RomFSVoiceSize,
			res.RomFSVoiceMapped, res.RomFSVoiceEntries)
	} else {
		fmt.Printf("romfs voice: disabled\n")
	}
	fmt.Printf("runtime: loader=%s in_game=%s release_ready=false\n",
		res.Validation.LoaderConfirmed, res.Validation.InGameConfirmed)
	for _, e := range res.Errors {
		fmt.Println("  ERROR:", e)
	}
	for _, w := range res.Warnings {
		fmt.Println("  WARNING:", w)
	}
	if !res.OK() {
		os.Exit(1)
	}
}

func runHash(args []string) {
	if len(args) == 0 {
		fatal(fmt.Errorf("hash needs at least one path"))
	}
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			fatal(err)
		}
		if !info.IsDir() {
			sum, n, err := importer.HashFile(arg)
			if err != nil {
				fatal(err)
			}
			fmt.Printf("%s  %d  %s\n", sum, n, filepath.ToSlash(arg))
			continue
		}
		var files []string
		err = filepath.WalkDir(arg, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if !d.IsDir() {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			fatal(err)
		}
		sort.Strings(files)
		for _, p := range files {
			sum, n, err := importer.HashFile(p)
			if err != nil {
				fatal(err)
			}
			fmt.Printf("%s  %d  %s\n", sum, n, filepath.ToSlash(p))
		}
	}
}

func runDoctor(cfg importer.Config) {
	fmt.Printf("go: %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	if p, err := os.Getwd(); err == nil {
		fmt.Printf("cwd: %s\n", filepath.Base(p))
	}
	if _, err := os.Stat(cfg.SourceRoot); err == nil {
		fmt.Printf("source-root: present\n")
	} else {
		fmt.Printf("source-root: MISSING\n")
	}
	if p, err := lookPath("zstd"); err == nil {
		fmt.Printf("zstd: %s\n", filepath.Base(p))
	} else {
		fmt.Printf("zstd: MISSING (roundtrip still works; recompress check skipped)\n")
	}
	if inv, err := importer.Inventory(cfg); err == nil {
		fmt.Printf("inventory: %d files, jp_msbt=%d en_msbt=%d\n", inv.FileCount, inv.Counts["jp_msbt"], inv.Counts["en_msbt"])
	}
}

func lookPath(name string) (string, error) {
	for _, dir := range strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)) {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("not found")
}

func writeReport(cfg importer.Config, name string, v any) error {
	if err := os.MkdirAll(cfg.ReportsDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(cfg.ReportsDir, name)
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(buf.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func shaBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
