package importer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Voice-language ExeFS patch identity.
//
// The values below were derived from the staged physical executable
// exefs/main (NSO0, ZBIC-compressed .text) and verified against the
// decompressed segment and its header SHA-256. They are deliberately tied to
// one build id and one whole-file hash; any update or different executable
// fails closed instead of applying offsets to an unknown layout.
const (
	voiceExeFSModule        = "main"
	voiceExeFSBuildID       = "db93b0125f4850601d61c3edde012f8eb2ecfe77"
	voiceExeFSSourceSHA256  = "616e7d906936ea4c2d908d0553cf69779e60242d769c40722267ee8bcb98e79a"
	voiceExeFSSourceSize    = 12025628
	voiceExeFSNSOFlags      = 0xbf
	voiceExeFSTextMemoryOff = 0x00000000
	voiceExeFSTextSize      = 0x01a452f0
	voiceExeFSTextSHA256    = "98bf22f6a6b27e1182a6eb64147e7b8c4463e69423f343ff9c1ee5e73261ea22"
	// SHA-256 of the compressed .text bytes as stored in the NSO file. The
	// decompressed hash above pins the mapped image; this hash pins the exact
	// compressed bytes a patch is derived from. Both are checked before a
	// patch record is emitted.
	voiceExeFSTextCompressedOff    = 0x00000104
	voiceExeFSTextCompressedSize   = 0x009753d0
	voiceExeFSTextCompressedSHA256 = "f2bf9a0f8fa90b741d678528bdabafbfba246d994c1f4138f2cae6bc10b35276"
	voiceExeFSPatchSet             = "FEFW-UNBURGER"
	voiceExeFSPatchFormat          = "ips32"
	voiceExeFSUncompressedOff      = 0x100 // NsoHeader size; the loader subtracts this from IPS offsets
	// voiceExeFSBuildIDFile is the main-module build id in the spelling the
	// runtime reports for the module (upper-case hex). A build-id keyed patch
	// lookup compares the file stem with that reported spelling, so the
	// patch file must carry it.
	voiceExeFSBuildIDFile = "DB93B0125F4850601D61C3EDDE012F8EB2ECFE77"
	// voiceExeFSDir is the executable layer directory inside a LayeredFS mod
	// folder, next to the mod's romfs directory. A single mod directory
	// therefore carries both the text overlay and the executable patch.
	voiceExeFSDir = "exefs"
)

// ExeFSVoiceTarget is one exact 4-byte instruction replacement.
type ExeFSVoiceTarget struct {
	Name        string `json:"name"`
	Function    string `json:"function"`
	VirtualAddr uint32 `json:"virtual_address"`
	ArchiveOff  uint32 `json:"uncompressed_archive_offset"`
	Original    string `json:"original_hex"`
	Replacement string `json:"replacement_hex"`
	Reason      string `json:"reason"`
}

type voiceExeFSWord [4]byte

type voiceExeFSReplace struct {
	name     string
	function string
	vaddr    uint32
	original voiceExeFSWord
	repl     voiceExeFSWord
	reason   string
}

// The voice language is stored as game field 0x10c in the global language
// object at 0x02234000. Zero selects Japanese; non-zero selects English.
//
//  1. 0x926738: the console-language detector (0x9264c0 -> 0x926720) ends by
//     storing its English/Japanese result. Forcing zero makes the default
//     Japanese before the first save or prologue voice plays.
//  2. 0x8b2570: the save deserializer restores field 0x10c. Forcing zero makes
//     an existing English save honor the forced Japanese voice setting.
//  3. 0x16d5e80: the English item in game::menu::ExtraSettingVoiceMenuItem
//     writes 1. Forcing zero makes selecting the English voice option keep
//     Japanese audio, so the selector cannot re-enable the English dub.
var voiceExeFSReplacements = []voiceExeFSReplace{
	{
		name:     "language-init voice default",
		function: "game language initializer (0x9264c0 -> voice setter 0x926720)",
		vaddr:    0x00926738,
		original: voiceExeFSWord{0x68, 0x32, 0x04, 0x39}, // strb w8, [x19, #0x10c]
		repl:     voiceExeFSWord{0x7f, 0x32, 0x04, 0x39}, // strb wzr, [x19, #0x10c]
		reason:   "force voice language 0 (Japanese) after console-language detection",
	},
	{
		name:     "save-load voice value",
		function: "save deserializer voice-language field store (0x8b2570)",
		vaddr:    0x008b2570,
		original: voiceExeFSWord{0xc8, 0x32, 0x04, 0x39}, // strb w8, [x22, #0x10c]
		repl:     voiceExeFSWord{0xdf, 0x32, 0x04, 0x39}, // strb wzr, [x22, #0x10c]
		reason:   "ignore a saved English voice setting",
	},
	{
		name:     "voice selector English item",
		function: "game::menu::ExtraSettingVoiceMenuItem English lambda (0x16d5e60)",
		vaddr:    0x016d5e80,
		original: voiceExeFSWord{0x68, 0x32, 0x04, 0x39}, // strb w8, [x19, #0x10c]
		repl:     voiceExeFSWord{0x7f, 0x32, 0x04, 0x39}, // strb wzr, [x19, #0x10c]
		reason:   "keep Japanese audio even if the English menu item is selected",
	},
}

// ExeFSVoicePatch is the deterministic, version-locked ExeFS IPS32 patch and
// its delivery metadata.
type ExeFSVoicePatch struct {
	Module       string             `json:"module"`
	BuildID      string             `json:"build_id"`
	SourceSHA    string             `json:"source_sha256"`
	SourceSize   int64              `json:"source_size"`
	Format       string             `json:"format"`
	PatchSet     string             `json:"patch_set"`
	Path         string             `json:"path"`
	InstallPath  string             `json:"install_path"`
	InstallPaths []string           `json:"install_paths"`
	SHA256       string             `json:"sha256"`
	Size         int64              `json:"size"`
	Targets      []ExeFSVoiceTarget `json:"targets"`
	Archive      *PatchPackage      `json:"archive,omitempty"`
}

// BuildVoiceExeFSPatch authenticates the staged main NSO and returns the
// deterministic IPS32 patch. The .text segment is ZBIC-compressed, so the
// builder cannot read an instruction at a virtual address as a plain file
// offset. It instead checks the whole-file SHA-256, the header's decompressed
// .text SHA-256 and the compressed .text SHA-256; those three pins prove the
// decompressed image (and therefore every original word) is the recorded one
// before a patch is emitted. A different executable or a changed compressed
// segment fails closed.
func BuildVoiceExeFSPatch(cfg Config, modRoot string) (*ExeFSVoicePatch, []byte, error) {
	modRoot = strings.TrimSpace(modRoot)
	if modRoot == "" {
		return nil, nil, fmt.Errorf("exefs voice patch requires the mod folder name")
	}
	mainPath := filepath.Join(cfg.SourceRoot, "exefs", voiceExeFSModule)
	data, err := os.ReadFile(mainPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read exefs/%s: %w", voiceExeFSModule, err)
	}
	if len(data) != voiceExeFSSourceSize {
		return nil, nil, fmt.Errorf("exefs/main size mismatch: got %d, want %d", len(data), voiceExeFSSourceSize)
	}
	whole := sha256.Sum256(data)
	if hex.EncodeToString(whole[:]) != voiceExeFSSourceSHA256 {
		return nil, nil, fmt.Errorf("exefs/main SHA-256 mismatch: got %s, want %s", hex.EncodeToString(whole[:]), voiceExeFSSourceSHA256)
	}
	if len(data) < 0x100 {
		return nil, nil, fmt.Errorf("exefs/main is shorter than the NSO0 header")
	}
	if string(data[0:4]) != "NSO0" {
		return nil, nil, fmt.Errorf("exefs/main is not NSO0")
	}
	version := binary.LittleEndian.Uint32(data[4:8])
	flags := binary.LittleEndian.Uint32(data[0x0c:0x10])
	buildID := data[0x40:0x60]
	textMem := binary.LittleEndian.Uint32(data[0x14:0x18])
	textSize := binary.LittleEndian.Uint32(data[0x18:0x1c])
	textHash := data[0xa0:0xc0]
	if version != 0 {
		return nil, nil, fmt.Errorf("unsupported NSO0 version %d", version)
	}
	if flags != voiceExeFSNSOFlags {
		return nil, nil, fmt.Errorf("unexpected NSO0 flags 0x%x, want 0x%x (ZBIC text + hashes)", flags, voiceExeFSNSOFlags)
	}
	gotBuildID := hex.EncodeToString(buildID)
	if !strings.HasPrefix(gotBuildID, voiceExeFSBuildID) || strings.Trim(gotBuildID[len(voiceExeFSBuildID):], "0") != "" {
		return nil, nil, fmt.Errorf("exefs/main build id mismatch: got %s, want %s plus zero padding", gotBuildID, voiceExeFSBuildID)
	}
	if textMem != voiceExeFSTextMemoryOff || textSize != voiceExeFSTextSize {
		return nil, nil, fmt.Errorf("unexpected .text layout: mem=0x%x size=0x%x", textMem, textSize)
	}
	if got := hex.EncodeToString(textHash); got != voiceExeFSTextSHA256 {
		return nil, nil, fmt.Errorf("exefs/main .text SHA-256 mismatch: got %s, want %s", got, voiceExeFSTextSHA256)
	}
	// The .text segment is ZBIC-compressed on disk. The decompressed hash in
	// the NSO header (checked above) pins the mapped image, and this hash pins
	// the exact compressed bytes at the recorded file offset. Together with the
	// whole-file hash they make a wrong image fail before any patch is written.
	textOff := binary.LittleEndian.Uint32(data[0x10:0x14])
	textCompressedSize := binary.LittleEndian.Uint32(data[0x60:0x64])
	if textOff != voiceExeFSTextCompressedOff || textCompressedSize != voiceExeFSTextCompressedSize {
		return nil, nil, fmt.Errorf("unexpected compressed .text layout: off=0x%x size=0x%x", textOff, textCompressedSize)
	}
	textEnd := uint64(textOff) + uint64(textCompressedSize)
	if textEnd > uint64(len(data)) {
		return nil, nil, fmt.Errorf("compressed .text exceeds exefs/main: end=0x%x file=0x%x", textEnd, len(data))
	}
	compressed := sha256.Sum256(data[textOff:textEnd])
	if got := hex.EncodeToString(compressed[:]); got != voiceExeFSTextCompressedSHA256 {
		return nil, nil, fmt.Errorf("exefs/main compressed .text SHA-256 mismatch: got %s, want %s", got, voiceExeFSTextCompressedSHA256)
	}

	patchData := buildVoiceExeFSIPS(voiceExeFSReplacements)
	sum := sha256.Sum256(patchData)
	installPath := voiceExeFSInstallPath(modRoot, voiceExeFSBuildID)
	if got := path.Base(installPath); got != voiceExeFSBuildIDFile+".ips" {
		return nil, nil, fmt.Errorf("exefs patch filename %q does not carry the reported build id %q", got, voiceExeFSBuildIDFile)
	}
	targets := make([]ExeFSVoiceTarget, 0, len(voiceExeFSReplacements))
	for _, r := range voiceExeFSReplacements {
		targets = append(targets, ExeFSVoiceTarget{
			Name:        r.name,
			Function:    r.function,
			VirtualAddr: r.vaddr,
			ArchiveOff:  voiceExeFSUncompressedOff + r.vaddr,
			Original:    hex.EncodeToString(r.original[:]),
			Replacement: hex.EncodeToString(r.repl[:]),
			Reason:      r.reason,
		})
	}
	return &ExeFSVoicePatch{
		Module:       voiceExeFSModule,
		BuildID:      voiceExeFSBuildID,
		SourceSHA:    voiceExeFSSourceSHA256,
		SourceSize:   int64(len(data)),
		Format:       voiceExeFSPatchFormat,
		PatchSet:     voiceExeFSPatchSet,
		Path:         installPath,
		InstallPath:  installPath,
		InstallPaths: []string{installPath},
		SHA256:       hex.EncodeToString(sum[:]),
		Size:         int64(len(patchData)),
		Targets:      targets,
	}, patchData, nil
}

// installPaths returns every path that carries the patch bytes, including old
// manifests that only recorded Path and InstallPath.
func (p *ExeFSVoicePatch) installPaths() []string {
	if len(p.InstallPaths) > 0 {
		return p.InstallPaths
	}
	paths := make([]string, 0, 2)
	if p.Path != "" {
		paths = append(paths, p.Path)
	}
	if p.InstallPath != "" && p.InstallPath != p.Path {
		paths = append(paths, p.InstallPath)
	}
	return paths
}

// fileSet returns the exact install paths and bytes written by the build.
func (p *ExeFSVoicePatch) fileSet(data []byte) map[string][]byte {
	files := make(map[string][]byte, len(p.InstallPaths))
	for _, install := range p.InstallPaths {
		files[install] = data
	}
	return files
}

// voiceExeFSInstallPath returns the patch path inside the edition's mod folder.
// The file lives in the mod's exefs layer, next to its romfs layer, so the mod
// directory that the runtime already loads for text also carries the
// executable patch. The stem is the module build id in the spelling the
// runtime reports for the module, which is the key its patch lookup uses.
func voiceExeFSInstallPath(modRoot, buildID string) string {
	return path.Join(modRoot, voiceExeFSDir, strings.ToUpper(buildID)+".ips")
}

// buildVoiceExeFSIPS serializes an IPS32 patch whose offsets are uncompressed
// NSO archive offsets (virtual address + 0x100). The loader subtracts its
// protected 0x100-byte header before writing the mapped module.
func buildVoiceExeFSIPS(replacements []voiceExeFSReplace) []byte {
	out := make([]byte, 0, 5+len(replacements)*10+4)
	out = append(out, 'I', 'P', 'S', '3', '2')
	for _, r := range replacements {
		off := voiceExeFSUncompressedOff + r.vaddr
		out = append(out,
			byte(off>>24), byte(off>>16), byte(off>>8), byte(off),
			byte(len(r.repl)>>8), byte(len(r.repl)),
		)
		out = append(out, r.repl[:]...)
	}
	return append(out, 'E', 'E', 'O', 'F')
}
