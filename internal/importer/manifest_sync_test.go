package importer

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- Shard editing helpers --------------------------------------------------

func patchShardPath(fx *patchTestFixture, rel string) string {
	return filepath.Join(fx.cfg.TranslationsDir, filepath.FromSlash(rel))
}

func readPatchShardFile(t *testing.T, path string) Shard {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read shard %s: %v", path, err)
	}
	var sh Shard
	if err := json.Unmarshal(b, &sh); err != nil {
		t.Fatalf("decode shard %s: %v", path, err)
	}
	return sh
}

func writePatchShardFile(t *testing.T, path string, sh Shard) []byte {
	t.Helper()
	b, err := marshalDeterministic(sh)
	if err != nil {
		t.Fatalf("encode shard: %v", err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("write shard %s: %v", path, err)
	}
	return b
}

// mutatePatchShard simulates a manual edit made directly to the working-tree
// shard, leaving translations/manifest.json stale on purpose.
func mutatePatchShard(t *testing.T, fx *patchTestFixture, rel string, fn func(*Shard)) []byte {
	t.Helper()
	path := patchShardPath(fx, rel)
	sh := readPatchShardFile(t, path)
	fn(&sh)
	return writePatchShardFile(t, path, sh)
}

func readPatchManifestFile(t *testing.T, cfg Config) (Manifest, []byte) {
	t.Helper()
	path := filepath.Join(cfg.TranslationsDir, "manifest.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var man Manifest
	if err := json.Unmarshal(b, &man); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	return man, b
}

func manifestFileByPath(t *testing.T, man Manifest, rel string) ManifestFile {
	t.Helper()
	for _, f := range man.Files {
		if f.Path == rel {
			return f
		}
	}
	t.Fatalf("manifest has no entry for %s", rel)
	return ManifestFile{}
}

func assertNoManifestTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read translations dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".fefw-manifest-") {
			t.Fatalf("leftover manifest temporary file: %s", e.Name())
		}
	}
}

// ---- (a) One valid manual RealTL edit ---------------------------------------

func TestManifestSyncSingleManualRealENEdit(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, oldManifest := readPatchManifestFile(t, fx.cfg)

	// A manual edit changes one record in the working tree only. The manifest
	// stays stale until the build synchronizes it.
	mutatePatchShard(t, fx, "unclassified/A.json", func(sh *Shard) {
		for i := range sh.Records {
			r := &sh.Records[i]
			if r.Source.Bank == "A" && r.Source.EntryIndex == 1 {
				r.Text.RealEN = strp("manual real a1")
				r.Review.Status = "CHANGE"
			}
		}
	})
	if b, err := os.ReadFile(filepath.Join(fx.cfg.TranslationsDir, "manifest.json")); err != nil || string(b) != string(oldManifest) {
		t.Fatalf("fixture manifest was unexpectedly changed before the build: %v", err)
	}

	if b, err := os.ReadFile(filepath.Join(fx.cfg.TranslationsDir, "manifest.json")); err != nil || string(b) != string(oldManifest) {
		t.Fatalf("fixture manifest was unexpectedly changed before the build: %v", err)
	}

	out := filepath.Join(fx.root, "out", "single-edit")
	var details []string
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:       fx.cfg,
		Edition:      EditionHonorifics,
		OutputDir:    out,
		BuildVersion: "test-build",
	}, func(p PatchProgress) {
		if p.Stage == "manifest" {
			details = append(details, p.Detail)
		}
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res))
	}
	for _, want := range []string{"detect:", "validate:", "recompute:", "write:", "revalidate:"} {
		found := false
		for _, d := range details {
			if strings.Contains(d, want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing manifest progress detail %q in %+v", want, details)
		}
	}
	if !res.ManifestSyncChanged || res.ManifestSyncTouched != 1 || res.ManifestSyncStatus != "PASS" {
		t.Fatalf("build manifest sync report: %+v", res)
	}

	man, manBytes := readPatchManifestFile(t, fx.cfg)
	if string(manBytes) == string(oldManifest) {
		t.Fatal("manifest bytes did not change")
	}
	if man.Counts.Records != 6 || man.Counts.RealEN != 2 {
		t.Fatalf("manifest counts: %+v", man.Counts)
	}
	if man.Counts.ByReviewStatus["CHANGE"] != 1 || man.Counts.ByReviewStatus["UNREVIEWED"] != 5 {
		t.Fatalf("manifest review counts: %+v", man.Counts.ByReviewStatus)
	}
	diskA, err := os.ReadFile(patchShardPath(fx, "unclassified/A.json"))
	if err != nil {
		t.Fatal(err)
	}
	if mf := manifestFileByPath(t, man, "unclassified/A.json"); mf.SHA256 != shaBytes(diskA) {
		t.Fatalf("manifest A sha is stale: %s != %s", mf.SHA256, shaBytes(diskA))
	}
	if mf := manifestFileByPath(t, man, "unclassified/B.json"); mf.SHA256 != shaBytes(mustReadFile(t, patchShardPath(fx, "unclassified/B.json"))) {
		t.Fatalf("manifest B sha changed unexpectedly")
	}

	// Release-tooling metadata is not derived from shard bytes. It must survive
	// the stale-SHA recomputation instead of being silently dropped.
	man.Extra = map[string]json.RawMessage{"release_note": json.RawMessage(`"kept"`)}
	for i := range man.Files {
		switch man.Files[i].Path {
		case "unclassified/A.json":
			man.Files[i].AcceptedPrevious = []string{"aaaa", "bbbb"}
			man.Files[i].Extra = map[string]json.RawMessage{"policy": json.RawMessage(`"managed"`)}
		case "unclassified/B.json":
			man.Files[i].AcceptedPrevious = []string{"cccc"}
		}
	}
	metaBytes, err := marshalDeterministic(man)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.cfg.TranslationsDir, "manifest.json"), metaBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	mutatePatchShard(t, fx, "unclassified/A.json", func(sh *Shard) {
		for i := range sh.Records {
			if sh.Records[i].Source.Bank == "A" && sh.Records[i].Source.EntryIndex == 2 {
				sh.Records[i].Text.RealEN = strp("metadata preserved edit")
			}
		}
	})
	res2, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:       fx.cfg,
		Edition:      EditionHonorifics,
		OutputDir:    filepath.Join(fx.root, "out", "metadata"),
		BuildVersion: "test-build",
	}, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !res2.OK() {
		t.Fatalf("build failed: %s", patchTestErrors(res2))
	}
	after, _ := readPatchManifestFile(t, fx.cfg)
	if got := string(after.Extra["release_note"]); got != `"kept"` {
		t.Fatalf("top-level manifest metadata lost: %q", got)
	}
	mfA := manifestFileByPath(t, after, "unclassified/A.json")
	if strings.Join(mfA.AcceptedPrevious, ",") != "aaaa,bbbb" {
		t.Fatalf("A accepted_previous lost: %#v", mfA.AcceptedPrevious)
	}
	if got := string(mfA.Extra["policy"]); got != `"managed"` {
		t.Fatalf("A per-file metadata lost: %q", got)
	}
	if mfB := manifestFileByPath(t, after, "unclassified/B.json"); strings.Join(mfB.AcceptedPrevious, ",") != "cccc" {
		t.Fatalf("B accepted_previous lost: %#v", mfB.AcceptedPrevious)
	}
	if mfA.SHA256 != shaBytes(mustReadFile(t, patchShardPath(fx, "unclassified/A.json"))) {
		t.Fatalf("A sha was not synchronized while preserving metadata")
	}

	texts := readPatchBankTexts(t, out, EditionHonorifics, "A")
	if texts[1] != "manual real a1" {
		t.Fatalf("manual edit not composed: %#v", texts)
	}
	assertNoManifestTempFiles(t, fx.cfg.TranslationsDir)
}

// TestManifestSyncProgressStages checks the shared helper's own stage order.
func TestManifestSyncProgressStages(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	mutatePatchShard(t, fx, "unclassified/A.json", func(sh *Shard) {
		for i := range sh.Records {
			if sh.Records[i].Source.Bank == "A" && sh.Records[i].Source.EntryIndex == 1 {
				sh.Records[i].Text.RealEN = strp("manual real a1")
			}
		}
	})
	var stages []string
	res, err := SyncCanonicalManifest(context.Background(), fx.cfg, fx.corp, EditionHonorifics, "", func(p ManifestSyncProgress) {
		if len(stages) == 0 || stages[len(stages)-1] != p.Stage {
			stages = append(stages, p.Stage)
		}
	})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Status != "PASS" || !res.Changed {
		t.Fatalf("sync result: %+v errors=%v", res, res.Errors)
	}
	want := []string{
		ManifestSyncStageDetect,
		ManifestSyncStageValidate,
		ManifestSyncStageRecompute,
		ManifestSyncStageWrite,
		ManifestSyncStageRevalidate,
	}
	if len(stages) != len(want) {
		t.Fatalf("stages %v, want %v", stages, want)
	}
	for i := range want {
		if stages[i] != want[i] {
			t.Fatalf("stages %v, want %v", stages, want)
		}
	}
}

// ---- (b) Stale manifest recovered automatically -----------------------------

func TestManifestSyncRecoversStaleSHAsAndCounts(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	_, oldManifest := fx.writeTranslations()

	mutatePatchShard(t, fx, "unclassified/A.json", func(sh *Shard) {
		for i := range sh.Records {
			if sh.Records[i].Source.Bank == "A" && sh.Records[i].Source.EntryIndex == 2 {
				sh.Records[i].Text.RealEN = strp("manual real a2")
			}
		}
	})
	mutatePatchShard(t, fx, "unclassified/B.json", func(sh *Shard) {
		for i := range sh.Records {
			if sh.Records[i].Source.Bank == "B" && sh.Records[i].Source.EntryIndex == 0 {
				sh.Records[i].Text.RealEN = strp("manual real b0")
			}
		}
	})
	// Explicitly restore the old manifest so both file hashes and aggregate
	// counts are behind the working tree.
	if err := os.WriteFile(filepath.Join(fx.cfg.TranslationsDir, "manifest.json"), oldManifest, 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(fx.root, "out", "stale")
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
	if !res.ManifestSyncChanged || res.ManifestSyncTouched != 2 {
		t.Fatalf("manifest sync census: %+v", res)
	}
	man, _ := readPatchManifestFile(t, fx.cfg)
	if man.Counts.RealEN != 3 {
		t.Fatalf("real_en count after sync: %d", man.Counts.RealEN)
	}
	for _, rel := range []string{"unclassified/A.json", "unclassified/B.json"} {
		disk := mustReadFile(t, patchShardPath(fx, rel))
		if mf := manifestFileByPath(t, man, rel); mf.SHA256 != shaBytes(disk) {
			t.Fatalf("%s sha not synchronized", rel)
		}
	}
}

// ---- (c) Immutable source corruption fails closed ---------------------------

func TestManifestSyncRejectsCanonicalSourceTamper(t *testing.T) {
	type tc struct {
		name   string
		setup  func(*patchTestFixture)
		mutate func(*Shard)
		want   string
	}
	cases := []tc{
		{
			name: "jp text",
			mutate: func(sh *Shard) {
				sh.Records[0].Text.JP = strp("tampered jp")
			},
			want: "JP: text fidelity mismatch",
		},
		{
			name: "official_en text",
			mutate: func(sh *Shard) {
				sh.Records[0].Text.OfficialEN = strp("tampered official")
			},
			want: "USen: text fidelity mismatch",
		},
		{
			name: "source label",
			mutate: func(sh *Shard) {
				sh.Records[0].Source.Label = "WRONG_LABEL"
			},
			want: "is not present in the authenticated bank",
		},
		{
			name: "source asset path",
			mutate: func(sh *Shard) {
				sh.Records[0].Source.OfficialENAsset = strp("Msg/USen/Z.msbt.zst")
			},
			want: "does not match authenticated asset",
		},
		{
			name: "source hash",
			mutate: func(sh *Shard) {
				sh.Records[0].Source.OfficialENSourceSHA256 = strp("deadbeef")
			},
			want: "source hash does not match authenticated",
		},
		{
			name: "source platform",
			mutate: func(sh *Shard) {
				sh.Records[0].Source.Platform = "switch1"
			},
			want: "source.platform",
		},
		{
			name: "source sequence",
			mutate: func(sh *Shard) {
				sh.Records[0].Context.SourceSequence = 99
			},
			want: "source_sequence",
		},
		{
			name: "label alias count",
			mutate: func(sh *Shard) {
				sh.Records[0].Context.LabelAliasCount = 2
			},
			want: "does not match authenticated alias count",
		},
		{
			name: "record id stability",
			mutate: func(sh *Shard) {
				sh.Records[0].RecordID += "-not-source-derived"
			},
			want: "record_id is not the stable source-derived id",
		},
		{
			name: "review status enum",
			mutate: func(sh *Shard) {
				sh.Records[0].Review.Status = "BOGUS"
			},
			want: "invalid review status",
		},
		{
			name:  "control marker",
			setup: func(fx *patchTestFixture) { setA3ControlOfficial(fx) },
			mutate: func(sh *Shard) {
				for i := range sh.Records {
					if sh.Records[i].Source.Bank == "A" && sh.Records[i].Source.EntryIndex == 3 {
						sh.Records[i].Text.OfficialEN = strp("official a3<#CTRL:0F>")
					}
				}
			},
			want: "USen: text fidelity mismatch",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newPatchTestFixture(t)
			if c.setup != nil {
				c.setup(fx)
			}
			fx.writeTranslations()
			_, oldManifest := readPatchManifestFile(t, fx.cfg)
			mutatePatchShard(t, fx, "unclassified/A.json", c.mutate)

			out := filepath.Join(fx.root, "out", strings.ReplaceAll(c.name, " ", "-"))
			res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
				Config:    fx.cfg,
				Edition:   EditionHonorifics,
				OutputDir: out,
			}, nil)
			if err != nil {
				t.Fatalf("unexpected setup error: %v", err)
			}
			if res.OK() {
				t.Fatalf("tampered shard was accepted: %+v", res)
			}
			if got := patchTestErrors(res); !strings.Contains(got, c.want) {
				t.Fatalf("error %q does not contain %q", got, c.want)
			}
			if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(oldManifest) {
				t.Fatal("manifest was modified despite failed validation")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("failed validation created output: %v", err)
			}
			assertNoManifestTempFiles(t, fx.cfg.TranslationsDir)
		})
	}
}

// ---- (d) Invalid No-Honorifics overlays fail closed -------------------------

func TestManifestSyncRejectsInvalidOverlaysWithoutHashRewrite(t *testing.T) {
	type tc struct {
		name   string
		mutate func(*Shard)
		want   string
	}
	idOf := func(fx *patchTestFixture, bank string, index int) string {
		return fx.record(bank, index).RecordID
	}
	editA2 := func(sh *Shard) {
		for i := range sh.Records {
			if sh.Records[i].Source.Bank == "A" && sh.Records[i].Source.EntryIndex == 2 {
				sh.Records[i].Text.RealEN = strp("manual edit")
			}
		}
	}
	cases := []tc{
		{
			name: "stale base hash",
			mutate: func(sh *Shard) {
				for i := range sh.Records {
					if sh.Records[i].Source.Bank == "A" && sh.Records[i].Source.EntryIndex == 0 {
						sh.Records[i].Text.RealEN = strp("edited after overlay")
					}
				}
			},
			want: "stale no-honorifics base hash",
		},
		{name: "unknown record", mutate: editA2, want: "unknown record"},
		{name: "inactive record", mutate: editA2, want: "without active real_en"},
		{name: "duplicate override", mutate: editA2, want: "duplicate no-honorifics override"},
		{name: "redundant override", mutate: editA2, want: "redundant"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newPatchTestFixture(t)
			fx.setRealEN("A", 0, strp("real a0"))
			fx.writeTranslations()
			var overrides []NoHonorificsOverride
			switch c.name {
			case "stale base hash":
				overrides = []NoHonorificsOverride{{
					RecordID:         idOf(fx, "A", 0),
					BaseRealENSHA256: shaHexString("real a0"),
					RealEN:           "no-honorific a0",
				}}
			case "unknown record":
				overrides = []NoHonorificsOverride{{
					RecordID:         "fefw:missing",
					BaseRealENSHA256: shaHexString("real a0"),
					RealEN:           "alternative",
				}}
			case "inactive record":
				overrides = []NoHonorificsOverride{{
					RecordID:         idOf(fx, "A", 1),
					BaseRealENSHA256: shaHexString("whatever"),
					RealEN:           "alternative",
				}}
			case "duplicate override":
				overrides = []NoHonorificsOverride{
					{RecordID: idOf(fx, "A", 0), BaseRealENSHA256: shaHexString("real a0"), RealEN: "one"},
					{RecordID: idOf(fx, "A", 0), BaseRealENSHA256: shaHexString("real a0"), RealEN: "two"},
				}
			case "redundant override":
				overrides = []NoHonorificsOverride{{
					RecordID:         idOf(fx, "A", 0),
					BaseRealENSHA256: shaHexString("real a0"),
					RealEN:           "real a0",
				}}
			}
			ovPath := fx.writeOverlay(overrides)
			_, oldManifest := readPatchManifestFile(t, fx.cfg)
			oldOverlay := mustReadFile(t, ovPath)
			mutatePatchShard(t, fx, "unclassified/A.json", c.mutate)

			out := filepath.Join(fx.root, "out", "overlay-"+strings.ReplaceAll(c.name, " ", "-"))
			res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
				Config:      fx.cfg,
				Edition:     EditionNoHonorifics,
				OutputDir:   out,
				OverlayPath: ovPath,
			}, nil)
			if err != nil {
				t.Fatalf("unexpected setup error: %v", err)
			}
			if res.OK() {
				t.Fatalf("invalid overlay was accepted: %+v", res)
			}
			got := patchTestErrors(res)
			if !strings.Contains(got, "editorial review blocker") || !strings.Contains(got, c.want) {
				t.Fatalf("error %q does not report the editorial blocker %q", got, c.want)
			}
			if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(oldManifest) {
				t.Fatal("manifest was rewritten despite an invalid overlay")
			}
			if after := mustReadFile(t, ovPath); string(after) != string(oldOverlay) {
				t.Fatal("overlay base hashes were rewritten")
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("failed overlay validation created output: %v", err)
			}
		})
	}
}

// ---- Inventory and malformed-shard failures ---------------------------------

func TestManifestSyncRejectsShardInventoryChanges(t *testing.T) {
	t.Run("missing shard", func(t *testing.T) {
		fx := newPatchTestFixture(t)
		fx.setRealEN("A", 0, strp("real a0"))
		fx.writeTranslations()
		_, oldManifest := readPatchManifestFile(t, fx.cfg)
		if err := os.Remove(patchShardPath(fx, "unclassified/B.json")); err != nil {
			t.Fatal(err)
		}
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:    fx.cfg,
			Edition:   EditionHonorifics,
			OutputDir: filepath.Join(fx.root, "out", "missing-shard"),
		}, nil)
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		if res.OK() || !strings.Contains(patchTestErrors(res), "missing from translations") {
			t.Fatalf("expected missing-shard rejection, got %s", patchTestErrors(res))
		}
		if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(oldManifest) {
			t.Fatal("manifest was modified after a missing shard")
		}
	})

	t.Run("extra shard", func(t *testing.T) {
		fx := newPatchTestFixture(t)
		fx.setRealEN("A", 0, strp("real a0"))
		fx.writeTranslations()
		_, oldManifest := readPatchManifestFile(t, fx.cfg)
		extra := filepath.Join(fx.cfg.TranslationsDir, "unclassified", "C.json")
		if err := os.WriteFile(extra, []byte("{\"schema_version\":1,\"records\":[]}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:    fx.cfg,
			Edition:   EditionHonorifics,
			OutputDir: filepath.Join(fx.root, "out", "extra-shard"),
		}, nil)
		if err != nil {
			t.Fatalf("unexpected setup error: %v", err)
		}
		if res.OK() || !strings.Contains(patchTestErrors(res), "not listed in the manifest") {
			t.Fatalf("expected extra-shard rejection, got %s", patchTestErrors(res))
		}
		if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(oldManifest) {
			t.Fatal("manifest was modified after an extra shard")
		}
	})

	t.Run("variant overlay is not a shard", func(t *testing.T) {
		fx := newPatchTestFixture(t)
		fx.setRealEN("A", 0, strp("real a0"))
		fx.writeTranslations()
		fx.writeOverlay(nil)
		res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
			Config:    fx.cfg,
			Edition:   EditionHonorifics,
			OutputDir: filepath.Join(fx.root, "out", "variant-ignored"),
		}, nil)
		if err != nil || !res.OK() {
			t.Fatalf("variant overlay was treated as a shard: %v %s", err, patchTestErrors(res))
		}
	})
}

func TestManifestSyncRejectsMalformedShard(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, oldManifest := readPatchManifestFile(t, fx.cfg)
	if err := os.WriteFile(patchShardPath(fx, "unclassified/A.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := BuildPatch(context.Background(), PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true,
		Config:    fx.cfg,
		Edition:   EditionHonorifics,
		OutputDir: filepath.Join(fx.root, "out", "malformed"),
	}, nil)
	if err != nil {
		t.Fatalf("unexpected setup error: %v", err)
	}
	if res.OK() || !strings.Contains(patchTestErrors(res), "invalid JSON") {
		t.Fatalf("expected malformed-shard rejection, got %s", patchTestErrors(res))
	}
	if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(oldManifest) {
		t.Fatal("manifest was modified after a malformed shard")
	}
}

func TestSameFileCaseCollisions(t *testing.T) {
	dir := t.TempDir()
	upper := filepath.Join(dir, "Result.json")
	lower := filepath.Join(dir, "result.json")
	if err := os.WriteFile(upper, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(upper, lower); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	files := map[string]ManifestFile{
		"Result.json": {Path: "Result.json"},
		"result.json": {Path: "result.json"},
	}
	got := sameFileCaseCollisions(dir, files)
	if len(got) != 1 || !strings.Contains(got[0], "same file") {
		t.Fatalf("collision not detected: %v", got)
	}
}

// ---- (e) Unchanged repeated builds are deterministic no-ops ------------------

func TestManifestSyncUnchangedBuildsAreNoOps(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	_, before := readPatchManifestFile(t, fx.cfg)

	for i := 0; i < 2; i++ {
		res, err := SyncCanonicalManifest(context.Background(), fx.cfg, fx.corp, EditionHonorifics, "", nil)
		if err != nil {
			t.Fatalf("sync %d: %v", i, err)
		}
		if res.Status != "PASS" || res.Changed {
			t.Fatalf("sync %d should be a no-op: %+v errors=%v", i, res, res.Errors)
		}
		if res.ManifestSHA256 != shaBytes(before) {
			t.Fatalf("sync %d manifest digest changed", i)
		}
		if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(before) {
			t.Fatalf("sync %d rewrote identical manifest bytes", i)
		}
	}

	out := filepath.Join(fx.root, "out", "repeat")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionHonorifics, OutputDir: out, BuildVersion: "test-build"}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("second build: %v %s", err, patchTestErrors(r2))
	}
	if r1.ManifestSyncChanged || r2.ManifestSyncChanged {
		t.Fatalf("unchanged build synced the manifest: %+v %+v", r1, r2)
	}
	if r1.ManifestSHA != r2.ManifestSHA {
		t.Fatalf("repeated builds produced different patch manifest hashes")
	}
	if r2.ReusedFiles != r1.Files || r2.CacheHits == 0 {
		t.Fatalf("second build did not reuse rebuilt shards: files=%d reused=%d cache=%d",
			r1.Files, r2.ReusedFiles, r2.CacheHits)
	}
	if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(before) {
		t.Fatal("repeated builds changed the canonical manifest")
	}
}

// TestManifestSyncUnchangedCorpusIsByteIdenticalAndDoesNotRewrite proves the
// strict requirement for an unchanged valid corpus: the sync returns PASS with
// Changed=false, the manifest bytes stay identical, the editorial metadata
// (including accepted_previous) survives, and the file is not rewritten at all.
func TestManifestSyncUnchangedCorpusIsByteIdenticalAndDoesNotRewrite(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	man, _ := readPatchManifestFile(t, fx.cfg)
	man.Extra = map[string]json.RawMessage{"release_note": json.RawMessage(`"kept"`)}
	for i := range man.Files {
		switch man.Files[i].Path {
		case "unclassified/A.json":
			man.Files[i].AcceptedPrevious = []string{"aaaa", "bbbb"}
			man.Files[i].Extra = map[string]json.RawMessage{"policy": json.RawMessage(`"managed"`)}
		case "unclassified/B.json":
			man.Files[i].AcceptedPrevious = []string{"cccc"}
		}
	}
	withMeta, err := marshalDeterministic(man)
	if err != nil {
		t.Fatal(err)
	}
	manPath := filepath.Join(fx.cfg.TranslationsDir, "manifest.json")
	if err := os.WriteFile(manPath, withMeta, 0o644); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(manPath)
	if err != nil {
		t.Fatal(err)
	}

	res, err := SyncCanonicalManifest(context.Background(), fx.cfg, fx.corp, EditionHonorifics, "", nil)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.Status != "PASS" || res.Changed || len(res.Touched) != 0 {
		t.Fatalf("unchanged sync must be a no-op: %+v errors=%v", res, res.Errors)
	}
	if res.ManifestSHA256 != shaBytes(withMeta) {
		t.Fatalf("unchanged sync reported a different manifest digest")
	}
	after, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(withMeta) {
		t.Fatalf("unchanged sync rewrote the manifest bytes")
	}
	afterInfo, err := os.Stat(manPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("unchanged sync replaced the manifest file instead of leaving it in place")
	}
	if !beforeInfo.ModTime().Equal(afterInfo.ModTime()) {
		t.Fatalf("unchanged sync touched the manifest mtime: %v -> %v", beforeInfo.ModTime(), afterInfo.ModTime())
	}
	var back Manifest
	if err := json.Unmarshal(after, &back); err != nil {
		t.Fatal(err)
	}
	if got := string(back.Extra["release_note"]); got != `"kept"` {
		t.Fatalf("top-level metadata lost: %q", got)
	}
	if got := strings.Join(manifestFileByPath(t, back, "unclassified/A.json").AcceptedPrevious, ","); got != "aaaa,bbbb" {
		t.Fatalf("accepted_previous lost: %q", got)
	}
	assertNoManifestTempFiles(t, fx.cfg.TranslationsDir)
}

func TestManifestSyncNoHonorificsUnchangedBuildIsNoOp(t *testing.T) {
	fx := newPatchTestFixture(t)
	fx.setRealEN("A", 0, strp("real a0"))
	fx.writeTranslations()
	ovPath := fx.writeOverlay([]NoHonorificsOverride{{
		RecordID:         fx.record("A", 0).RecordID,
		BaseRealENSHA256: shaHexString("real a0"),
		RealEN:           "no-honorific a0",
	}})
	_, before := readPatchManifestFile(t, fx.cfg)

	out := filepath.Join(fx.root, "out", "no-hon-repeat")
	opt := PatchOptions{SkipVoiceExeFSPatch: true, SkipVoiceRomFSPatch: true, Config: fx.cfg, Edition: EditionNoHonorifics, OutputDir: out, OverlayPath: ovPath}
	r1, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r1.OK() {
		t.Fatalf("first build: %v %s", err, patchTestErrors(r1))
	}
	r2, err := BuildPatch(context.Background(), opt, nil)
	if err != nil || !r2.OK() {
		t.Fatalf("second build: %v %s", err, patchTestErrors(r2))
	}
	if r1.ManifestSyncChanged || r2.ManifestSyncChanged || r1.Overrides != 1 || r2.Overrides != 1 {
		t.Fatalf("no-honorifics sync/repeat report: %+v %+v", r1, r2)
	}
	if _, after := readPatchManifestFile(t, fx.cfg); string(after) != string(before) {
		t.Fatal("no-honorifics builds changed the canonical manifest")
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// TestManifestSerializerPreservesMetadataRoundTrip proves that the canonical
// serializer and the metadata-aware builder keep release-tooling fields byte
// stable instead of dropping them during recomputation.
func TestManifestSerializerPreservesMetadataRoundTrip(t *testing.T) {
	shardBytes, err := marshalDeterministic(Shard{SchemaVersion: 1, Records: []Record{{RecordID: "r1", Function: "other", Text: Text{}, Review: Review{Status: "UNREVIEWED"}}}})
	if err != nil {
		t.Fatal(err)
	}
	previous := &Manifest{
		SchemaVersion: 1,
		Extra:         map[string]json.RawMessage{"release": json.RawMessage(`"v1"`)},
		Files: []ManifestFile{{
			Path:             "other/A.json",
			SHA256:           "stale",
			Records:          1,
			Type:             "other",
			AcceptedPrevious: []string{"deadbeef"},
			Extra:            map[string]json.RawMessage{"policy": json.RawMessage(`"managed"`)},
		}},
	}
	man, raw, err := BuildManifestFromShardsWithPrevious(map[string][]byte{"other/A.json": shardBytes}, previous)
	if err != nil {
		t.Fatal(err)
	}
	if len(man.Files) != 1 || man.Files[0].SHA256 != shaBytes(shardBytes) {
		t.Fatalf("recomputed sha wrong: %#v", man.Files)
	}
	if len(man.Files[0].AcceptedPrevious) != 1 || man.Files[0].AcceptedPrevious[0] != "deadbeef" {
		t.Fatalf("accepted_previous dropped: %#v", man.Files[0])
	}
	if string(man.Files[0].Extra["policy"]) != `"managed"` || string(man.Extra["release"]) != `"v1"` {
		t.Fatalf("unknown metadata dropped: file=%#v top=%#v", man.Files[0].Extra, man.Extra)
	}
	var back Manifest
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	secondPass, err := marshalDeterministic(back)
	if err != nil {
		t.Fatal(err)
	}
	if string(secondPass) != string(raw) {
		t.Fatalf("metadata round trip is not byte stable:\nfirst=%s\nsecond=%s", raw, secondPass)
	}
}
