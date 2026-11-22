package importer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 60 Hz ExeFS timing patch.
//
// Scope: a standalone, build-id-locked IPS32 artifact. It is not wired into
// BuildPatch, the TUI, the default translation builder or any installer. The
// artifact is delivered as one build-id-named file in an `exefs/` mod layer,
// next to (not merged with) the undub voice patch.
//
// # Presentation
//
// `gxc` presents through the wrapper at 0x005d170, the only place in the
// executable that calls nvnWindowGetPresentInterval / nvnWindowSetPresentInterval
// (GOT slots 0x021710d0 / 0x021710d8) and nvnQueuePresentTexture (0x02171000,
// one call site at 0x005d1d8). The interval it requests is the caller-supplied
// fifth argument (`mov w22, w4` at 0x005d18c). The record replaces that move
// with `mov w22, #1`, so every present request is one presentation per 60 Hz
// vblank.
//
// # Per-iteration timers and the display-rate field
//
// The engine's own step idiom is
//
//	step = 16.7 ms * (60 / display_rate)
//
// where display_rate is not measured at runtime. It is hardcoded once at boot:
//
//	0x007bf1ac  mov   w9, #30            (c9 03 80 52)
//	0x007bf1b4  adrp  x8, 0x21e6000
//	0x007bf1b8  add   x8, x8, #0xd8      ; &*(0x21e60d8), the display object slot
//	0x007bf1bc  ldr   x8, [x8]
//	0x007bf1c0  str   w9, [x8, #0x1dc]   ; display-rate field = 30
//
// 0x007bf180 is a one-time initialiser reached from the start-up routine
// 0x00669520 (guarded by the byte at 0x022096d8, next to the voice-language
// initialiser 0x009264c0), so the field stays 30 for the lifetime of the
// process. With a 60 Hz iteration loop, every timer of the idiom above advances
// 33.4 ms per callback, i.e. two original 30 FPS frames per rendered frame.
// Changing the immediate to 60 makes those timers advance 16.7 ms per callback,
// which is one 1/60 s unit at 60 rendered frames per second. Audio, lip-sync and
// movie playback are host-driven and do not read this field.
//
// # Frame-time chain
//
// The remaining records keep the manager's time chain consistent with the
// 60 Hz present rate:
//
//   - the measured-duration virtual 0x0180eea0 would otherwise return
//     max(60/display_rate, raw); the `fcsel` that applies that floor becomes
//     `fmov s1, s0`, so measured is the raw frame duration;
//   - the previous-value clamp block at 0x0180ef44 becomes an accumulator over
//     the measured duration that publishes a 30 Hz step flag at 0x022a5d2c.
//     Its `adrp x9, 0x022a5000` is encoded at the block's real PC (imm 0xa97
//     pages), so the following `strb w8, [x9, #0xd2c]` targets the module .bss
//     flag instead of 0x03ab3d2c;
//   - the measured-duration override at +0x40 is selected unconditionally, the
//     fixed-step override at +0x78 is disabled, both reads of the latched
//     game-time scale +0x64 return 1.0, and the accumulator at +0x168 starts at
//     zero.
//
// # Verified behaviour and limitation
//
// The configuration was verified in game at 60 Hz: the map cursor, phase
// transitions and the other systems that use the display-rate field behave as
// intended. The dialogue text reveal remains faster than intended; the reveal
// does not follow this field, and the artifact makes no claim about its
// mechanism. The display-rate field is set to 60 unconditionally, so the
// artifact is intended only for a 60 Hz present rate.
const (
	fps60PatchSet = "FEFW-FPS60"

	// The FPS artifact targets the same authenticated executable as the voice
	// patch, so the identity pins are shared rather than duplicated. A different
	// build fails closed before any record is emitted.
	fps60Module               = voiceExeFSModule
	fps60BuildID              = voiceExeFSBuildID
	fps60BuildIDFile          = voiceExeFSBuildIDFile
	fps60SourceSHA256         = voiceExeFSSourceSHA256
	fps60SourceSize           = voiceExeFSSourceSize
	fps60NSOFlags             = voiceExeFSNSOFlags
	fps60TextMemoryOff        = voiceExeFSTextMemoryOff
	fps60TextSize             = voiceExeFSTextSize
	fps60TextSHA256           = voiceExeFSTextSHA256
	fps60TextCompressedOff    = voiceExeFSTextCompressedOff
	fps60TextCompressedSize   = voiceExeFSTextCompressedSize
	fps60TextCompressedSHA256 = voiceExeFSTextCompressedSHA256
	fps60UncompressedOff      = voiceExeFSUncompressedOff
	fps60PatchFormat          = voiceExeFSPatchFormat

	// fps60ArtifactSHA256 is the identity of the verified artifact: 139 bytes,
	// nine records, IPS32. The builder refuses to emit a different byte image.
	fps60ArtifactSHA256 = "eb56d4c46fab9b4b256ff5e81074d4de32092af78e2f66efa98d178bf1fc2b35"

	// fps60GateFlagGlobal is the 30 Hz step flag published by the accumulator.
	fps60GateFlagGlobal = 0x022a5d2c

	fps60CapVaddr            = 0x005d18c
	fps60DisplayRateVaddr    = 0x007bf1ac
	fps60FloorVaddr          = 0x0180ef24
	fps60GateVaddr           = 0x0180ef44
	fps60MeasuredPathVaddr   = 0x0180f348
	fps60ScaleVaddrPrimary   = 0x0180f3e8
	fps60FixedStepVaddr      = 0x0180f3f4
	fps60ScaleVaddrOverride  = 0x0180f404
	fps60AccumulatorInitAddr = 0x0181077c
)

// Exact record bytes, from the authenticated decompressed .text.
const (
	fps60CapOrigHex        = "f603042a" // mov w22, w4
	fps60CapReplHex        = "36008052" // mov w22, #1
	fps60DisplayOrigHex    = "c9038052" // mov w9, #30
	fps60DisplayReplHex    = "89078052" // mov w9, #60
	fps60FloorOrigHex      = "214c201e" // fcsel s1, s1, s0, mi
	fps60FloorReplHex      = "0140201e" // fmov s1, s0
	fps60MeasuredPathOrig  = "68024139" // ldrb w8, [x19, #0x40]
	fps60MeasuredPathRepl  = "28008052" // mov w8, #1
	fps60ScaleOrigHex      = "616640bd" // ldr s1, [x19, #0x64]
	fps60ScaleReplHex      = "01102e1e" // fmov s1, #1.0
	fps60FixedStepOrigHex  = "68e24139" // ldrb w8, [x19, #0x78]
	fps60FixedStepReplHex  = "08008052" // mov w8, #0
	fps60AccumInitOrigHex  = "086801b9" // str w8, [x0, #0x168]
	fps60AccumInitReplHex  = "1f6801b9" // str wzr, [x0, #0x168]
	fps60GateStoreCheckHex = "28b13439" // strb w8, [x9, #0xd2c]
)

// fps60GateOrigHex is the replaced previous-value clamp at 0x0180ef44:
//
//	ldr  s0, [x19, #0x168]
//	scvtf s2, s0
//	fmov s0, #10.0
//	fadd s3, s2, s0
//	fmov s0, #2.0
//	fcmp s1, s3
//	b.gt 0x0180ef70
//	fcmp s1, s2
//	fmov s0, s1
//	b.le 0x0180ef70
//	fmov s0, s2
const fps60GateOrigHex = "606a41bd" + "02d8215e" + "0090241e" + "4328201e" +
	"0010201e" + "2020231e" + "ac000054" + "2020221e" + "2040201e" + "4d000054" +
	"4040201e"

// fps60GateReplHex is the accumulator:
//
//	adrp  x9, 0x022a5000      a95400f0   (encoded at PC 0x0180ef44)
//	ldr   s0, [x19, #0x168]   606a41bd
//	fadd  s0, s0, s1          0028211e   ; acc += measured
//	fmov  s2, #2.0            0210201e
//	fcmp  s0, s2              0020221e
//	cset  w8, ge              e8b79f1a   ; gate = acc >= 2.0
//	fsub  s3, s0, s2          0338221e
//	fcsel s0, s3, s0, ge      60ac201e
//	str   s0, [x19, #0x168]   606a01bd
//	strb  w8, [x9, #0xd2c]    28b13439   ; 0x022a5d2c
//	fmov  s0, s1              2040201e   ; return measured unchanged
const fps60GateReplHex = "a95400f0" + "606a41bd" + "0028211e" + "0210201e" +
	"0020221e" + "e8b79f1a" + "0338221e" + "60ac201e" + "606a01bd" + "28b13439" +
	"2040201e"

// ExeFSFPSTarget is one IPS32 record with the evidence needed for an
// independent per-location review.
type ExeFSFPSTarget struct {
	Name        string `json:"name"`
	Role        string `json:"role"`
	Function    string `json:"function"`
	VirtualAddr uint32 `json:"virtual_address"`
	ArchiveOff  uint32 `json:"uncompressed_archive_offset"`
	Original    string `json:"original_hex"`
	Replacement string `json:"replacement_hex"`
	Instruction string `json:"instruction"`
	Reason      string `json:"reason"`
}

// ExeFSFPSPatch is the deterministic, version-locked ExeFS IPS32 patch and its
// delivery metadata. It is deliberately separate from ExeFSVoicePatch.
type ExeFSFPSPatch struct {
	Module     string           `json:"module"`
	BuildID    string           `json:"build_id"`
	SourceSHA  string           `json:"source_sha256"`
	SourceSize int64            `json:"source_size"`
	Format     string           `json:"format"`
	PatchSet   string           `json:"patch_set"`
	FileName   string           `json:"file_name"`
	SHA256     string           `json:"sha256"`
	Size       int64            `json:"size"`
	Targets    []ExeFSFPSTarget `json:"targets"`
	Notes      string           `json:"notes"`
}

// fps60Record is one IPS32 record of arbitrary length with its review evidence.
type fps60Record struct {
	name        string
	role        string
	function    string
	vaddr       uint32
	original    []byte
	repl        []byte
	instruction string
	reason      string
}

func fps60Hex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic("fps60 fixed hex: " + err.Error())
	}
	return b
}

// fps60Replacements returns the complete plan in ascending virtual-address
// order, which IPS32 and the overlap checks require.
func fps60Replacements() []fps60Record {
	return []fps60Record{
		{
			name:        "present interval forced to 60 Hz",
			role:        "present-interval-cap",
			function:    "gxc presentation wrapper 0x005d170 (present-interval selection)",
			vaddr:       fps60CapVaddr,
			original:    fps60Hex(fps60CapOrigHex),
			repl:        fps60Hex(fps60CapReplHex),
			instruction: "mov w22, w4 -> mov w22, #1",
			reason: "the wrapper passes w22 to nvnWindowSetPresentInterval and rewrites " +
				"it only when it differs from nvnWindowGetPresentInterval; forcing 1 " +
				"requests one presentation per 60 Hz vblank",
		},
		{
			name:        "display-rate field initialised to 60",
			role:        "display-rate-initialisation",
			function:    "app clock initialiser 0x007bf180 (one-time boot init from 0x00669520)",
			vaddr:       fps60DisplayRateVaddr,
			original:    fps60Hex(fps60DisplayOrigHex),
			repl:        fps60Hex(fps60DisplayReplHex),
			instruction: "mov w9, #30 -> mov w9, #60",
			reason: "0x007bf1c0 stores this value into [*(0x21e60d8)+0x1dc], the " +
				"display-rate field read by the engine's 16.7 ms * (60/rate) per-iteration " +
				"timers; at 60 the timers add 16.7 ms per callback instead of 33.4 ms",
		},
		{
			name:        "measured frame duration floor removed",
			role:        "measured-duration-raw",
			function:    "app::time::Manager measured-duration virtual 0x0180eea0 (floor selection)",
			vaddr:       fps60FloorVaddr,
			original:    fps60Hex(fps60FloorOrigHex),
			repl:        fps60Hex(fps60FloorReplHex),
			instruction: "fcsel s1, s1, s0, mi -> fmov s1, s0",
			reason: "max(60/display_rate, raw) pins the measured duration at the display " +
				"rate's frame length; returning raw keeps measured equal to the true frame " +
				"duration at every rate",
		},
		{
			name:     "30 Hz simulation-step accumulator",
			role:     "simulation-step-gate",
			function: "app::time::Manager measured-duration virtual 0x0180eea0 (block at 0x0180ef44, called once per frame)",
			vaddr:    fps60GateVaddr,
			original: fps60Hex(fps60GateOrigHex),
			repl:     fps60Hex(fps60GateReplHex),
			instruction: "previous-value clamp -> accumulator over measured duration; " +
				"publishes 0x022a5d2c = 1 when 2.0 measured units (one 30 FPS frame) " +
				"have accumulated",
			reason: "the block already runs once per frame and owns the measured frame " +
				"duration; the corrected ADRP encodes the block's real PC (0x0180ef44) so " +
				"the flag store targets the module .bss at 0x022a5d2c rather than 0x03ab3d2c",
		},
		{
			name:        "measured-delta override forced on",
			role:        "measured-duration-path",
			function:    "app::time::Manager update 0x0180f2a0 (stage A override selection)",
			vaddr:       fps60MeasuredPathVaddr,
			original:    fps60Hex(fps60MeasuredPathOrig),
			repl:        fps60Hex(fps60MeasuredPathRepl),
			instruction: "ldrb w8, [x19, #0x40] -> mov w8, #1",
			reason: "selects the measured-duration branch unconditionally so delta_A is " +
				"the frame duration refreshed once per frame by 0x0180eea0",
		},
		{
			name:        "stage B ignores latched game-time scale",
			role:        "game-time-scale",
			function:    "app::time::Manager update 0x0180f2a0 (stage B, delta_B = delta_A * +0x64)",
			vaddr:       fps60ScaleVaddrPrimary,
			original:    fps60Hex(fps60ScaleOrigHex),
			repl:        fps60Hex(fps60ScaleReplHex),
			instruction: "ldr s1, [x19, #0x64] -> fmov s1, #1.0",
			reason: "the per-scene performance governor can latch +0x64 at boot and is " +
				"not guaranteed to re-select its fastest row on the live path; forcing the " +
				"stage-B multiplier to 1.0 makes delta_B equal the measured delta_A",
		},
		{
			name:        "fixed-step override path disabled",
			role:        "fixed-step-override",
			function:    "app::time::Manager update 0x0180f2a0 (stage B override flag +0x78)",
			vaddr:       fps60FixedStepVaddr,
			original:    fps60Hex(fps60FixedStepOrigHex),
			repl:        fps60Hex(fps60FixedStepReplHex),
			instruction: "ldrb w8, [x19, #0x78] -> mov w8, #0",
			reason: "the +0x78 branch would replace delta_A with the fixed +0x7c value; " +
				"forcing the flag off keeps the measured-delta stage-B path unconditional",
		},
		{
			name:        "stage B override ignores latched game-time scale",
			role:        "game-time-scale-override",
			function:    "app::time::Manager update 0x0180f2a0 (stage B override, delta_B = +0x7c * +0x64)",
			vaddr:       fps60ScaleVaddrOverride,
			original:    fps60Hex(fps60ScaleOrigHex),
			repl:        fps60Hex(fps60ScaleReplHex),
			instruction: "ldr s1, [x19, #0x64] -> fmov s1, #1.0",
			reason: "the alternate stage-B path reads the same +0x64; neutralising it " +
				"here keeps the measured delta if a scene enables that override",
		},
		{
			name:        "step accumulator initialised to zero",
			role:        "step-accumulator-init",
			function:    "app::time::Manager constructor 0x018106a4 (field +0x168)",
			vaddr:       fps60AccumulatorInitAddr,
			original:    fps60Hex(fps60AccumInitOrigHex),
			repl:        fps60Hex(fps60AccumInitReplHex),
			instruction: "str w8, [x0, #0x168] (w8 = 4) -> str wzr, [x0, #0x168]",
			reason: "+0x168 was the old clamp limit and is now the accumulator; starting " +
				"it at zero makes the first step land one 1/30 s boundary later",
		},
	}
}

// fps60ExpectedRecord is the immutable byte-level identity of one record.
type fps60ExpectedRecord struct {
	vaddr uint32
	orig  string
	repl  string
}

// fps60ExpectedPlan pins every record, in order. Any edit to the plan must be
// an explicit, reviewed change here; the artifact SHA check below then pins the
// serialized result.
var fps60ExpectedPlan = []fps60ExpectedRecord{
	{fps60CapVaddr, fps60CapOrigHex, fps60CapReplHex},
	{fps60DisplayRateVaddr, fps60DisplayOrigHex, fps60DisplayReplHex},
	{fps60FloorVaddr, fps60FloorOrigHex, fps60FloorReplHex},
	{fps60GateVaddr, fps60GateOrigHex, fps60GateReplHex},
	{fps60MeasuredPathVaddr, fps60MeasuredPathOrig, fps60MeasuredPathRepl},
	{fps60ScaleVaddrPrimary, fps60ScaleOrigHex, fps60ScaleReplHex},
	{fps60FixedStepVaddr, fps60FixedStepOrigHex, fps60FixedStepReplHex},
	{fps60ScaleVaddrOverride, fps60ScaleOrigHex, fps60ScaleReplHex},
	{fps60AccumulatorInitAddr, fps60AccumInitOrigHex, fps60AccumInitReplHex},
}

// fps60ADRPTarget decodes an ADRP immediate to its target page address.
func fps60ADRPTarget(pc, word uint32) uint32 {
	immlo := (word >> 29) & 3
	immhi := (word >> 5) & 0x7ffff
	imm := int64(immhi<<2 | immlo)
	if imm&(1<<20) != 0 {
		imm -= 1 << 21
	}
	return uint32(uint64(pc&^0xfff) + uint64(imm)<<12)
}

// validateFPS60Plan applies the IPS32 layout rules, checks the plan against the
// pinned record table, and verifies the two encodings whose correctness is not
// obvious from the bytes alone: the display-rate immediate and the gate block's
// PC-relative flag address.
func validateFPS60Plan(records []fps60Record) error {
	if len(records) != len(fps60ExpectedPlan) {
		return fmt.Errorf("60 Hz plan has %d records, want %d", len(records), len(fps60ExpectedPlan))
	}
	prevEnd := uint32(0)
	for i, r := range records {
		if len(r.original) != len(r.repl) || len(r.repl) == 0 {
			return fmt.Errorf("%s: original %d bytes, replacement %d bytes", r.name, len(r.original), len(r.repl))
		}
		if hex.EncodeToString(r.original) == hex.EncodeToString(r.repl) {
			return fmt.Errorf("%s replacement is a no-op", r.name)
		}
		if r.vaddr%4 != 0 || uint64(r.vaddr)+uint64(len(r.repl)) > uint64(fps60TextSize) {
			return fmt.Errorf("%s virtual address 0x%x is not a valid .text range", r.name, r.vaddr)
		}
		if len(r.repl) > 0xffff {
			return fmt.Errorf("%s replacement exceeds the IPS32 16-bit size field", r.name)
		}
		if r.vaddr < prevEnd {
			return fmt.Errorf("%s virtual address 0x%x overlaps or is not ascending", r.name, r.vaddr)
		}
		want := fps60ExpectedPlan[i]
		if r.vaddr != want.vaddr ||
			hex.EncodeToString(r.original) != want.orig ||
			hex.EncodeToString(r.repl) != want.repl {
			return fmt.Errorf("record %d at 0x%x does not match the pinned bytes (orig %s, repl %s)",
				i+1, r.vaddr, hex.EncodeToString(r.original), hex.EncodeToString(r.repl))
		}
		prevEnd = r.vaddr + uint32(len(r.repl))
	}

	var display, gate *fps60Record
	for i := range records {
		switch records[i].vaddr {
		case fps60DisplayRateVaddr:
			display = &records[i]
		case fps60GateVaddr:
			gate = &records[i]
		}
	}
	if display == nil || gate == nil {
		return fmt.Errorf("60 Hz plan is missing the display-rate or gate record")
	}
	origWord := binary.LittleEndian.Uint32(display.original)
	replWord := binary.LittleEndian.Uint32(display.repl)
	if origWord != 0x528003c9 {
		return fmt.Errorf("display-rate original word 0x%08x is not `mov w9, #30`", origWord)
	}
	if replWord != 0x52800789 {
		return fmt.Errorf("display-rate replacement word 0x%08x is not `mov w9, #60`", replWord)
	}
	if got, want := binary.LittleEndian.Uint16(display.repl[2:]), binary.LittleEndian.Uint16(display.original[2:]); got != want {
		return fmt.Errorf("display-rate replacement changed the MOVZ opcode halfword: %04x != %04x", got, want)
	}
	if len(gate.repl) != 44 {
		return fmt.Errorf("gate block must be 44 bytes, got %d", len(gate.repl))
	}
	if target := fps60ADRPTarget(gate.vaddr, binary.LittleEndian.Uint32(gate.repl[0:4])); target+0xd2c != fps60GateFlagGlobal {
		return fmt.Errorf("gate block ADRP page 0x%x + 0xd2c is not the step flag 0x%x", target, fps60GateFlagGlobal)
	}
	if got := hex.EncodeToString(gate.repl[36:40]); got != fps60GateStoreCheckHex {
		return fmt.Errorf("gate block flag store = %s, want strb w8, [x9, #0xd2c]", got)
	}
	return nil
}

// fps60VoiceOverlap reports every voice-patch record that overlaps an FPS
// record, in virtual-address space. Both patches are applied to the same image.
func fps60VoiceOverlap(records []fps60Record) []string {
	var out []string
	for _, v := range voiceExeFSReplacements {
		vStart := v.vaddr
		vEnd := vStart + uint32(len(v.original))
		for _, r := range records {
			start := r.vaddr
			end := start + uint32(len(r.repl))
			if start < vEnd && vStart < end {
				out = append(out, fmt.Sprintf("%s overlaps %s", r.name, v.name))
			}
		}
	}
	return out
}

// buildFPS60IPS serialises an IPS32 patch whose offsets are uncompressed NSO
// archive offsets (virtual address + 0x100). The runtime subtracts its
// protected 0x100-byte header before writing the mapped module.
func buildFPS60IPS(records []fps60Record) []byte {
	out := make([]byte, 0, 5+len(records)*6+64+4)
	out = append(out, 'I', 'P', 'S', '3', '2')
	for _, r := range records {
		off := fps60UncompressedOff + r.vaddr
		out = append(out,
			byte(off>>24), byte(off>>16), byte(off>>8), byte(off),
			byte(len(r.repl)>>8), byte(len(r.repl)),
		)
		out = append(out, r.repl...)
	}
	return append(out, 'E', 'E', 'O', 'F')
}

// authenticateFPS60Image checks every recorded identity pin. The instruction
// bytes can only be inspected after decompression; the header's decompressed
// .text hash is therefore the fail-closed proof for the mapped image, and the
// compressed-.text hash pins the bytes on disk.
func authenticateFPS60Image(data []byte) error {
	if len(data) != fps60SourceSize {
		return fmt.Errorf("exefs/main size mismatch: got %d, want %d", len(data), fps60SourceSize)
	}
	whole := sha256.Sum256(data)
	if got := hex.EncodeToString(whole[:]); got != fps60SourceSHA256 {
		return fmt.Errorf("exefs/main SHA-256 mismatch: got %s, want %s", got, fps60SourceSHA256)
	}
	if len(data) < 0x100 {
		return fmt.Errorf("exefs/main is shorter than the NSO0 header")
	}
	if string(data[0:4]) != "NSO0" {
		return fmt.Errorf("exefs/main is not NSO0")
	}
	if version := binary.LittleEndian.Uint32(data[4:8]); version != 0 {
		return fmt.Errorf("unsupported NSO0 version %d", version)
	}
	if flags := binary.LittleEndian.Uint32(data[0x0c:0x10]); flags != fps60NSOFlags {
		return fmt.Errorf("unexpected NSO0 flags 0x%x, want 0x%x (ZBIC text + hashes)", flags, fps60NSOFlags)
	}
	buildID := hex.EncodeToString(data[0x40:0x60])
	if !strings.HasPrefix(buildID, fps60BuildID) || strings.Trim(buildID[len(fps60BuildID):], "0") != "" {
		return fmt.Errorf("exefs/main build id mismatch: got %s, want %s plus zero padding", buildID, fps60BuildID)
	}
	textMem := binary.LittleEndian.Uint32(data[0x14:0x18])
	textSize := binary.LittleEndian.Uint32(data[0x18:0x1c])
	if textMem != fps60TextMemoryOff || textSize != fps60TextSize {
		return fmt.Errorf("unexpected .text layout: mem=0x%x size=0x%x", textMem, textSize)
	}
	if got := hex.EncodeToString(data[0xa0:0xc0]); got != fps60TextSHA256 {
		return fmt.Errorf("exefs/main .text SHA-256 mismatch: got %s, want %s", got, fps60TextSHA256)
	}
	textOff := binary.LittleEndian.Uint32(data[0x10:0x14])
	textCompressedSize := binary.LittleEndian.Uint32(data[0x60:0x64])
	if textOff != fps60TextCompressedOff || textCompressedSize != fps60TextCompressedSize {
		return fmt.Errorf("unexpected compressed .text layout: off=0x%x size=0x%x", textOff, textCompressedSize)
	}
	textEnd := uint64(textOff) + uint64(textCompressedSize)
	if textEnd > uint64(len(data)) {
		return fmt.Errorf("compressed .text exceeds exefs/main: end=0x%x file=0x%x", textEnd, len(data))
	}
	compressed := sha256.Sum256(data[textOff:textEnd])
	if got := hex.EncodeToString(compressed[:]); got != fps60TextCompressedSHA256 {
		return fmt.Errorf("exefs/main compressed .text SHA-256 mismatch: got %s, want %s", got, fps60TextCompressedSHA256)
	}
	return nil
}

// BuildFPS60ExeFSPatch authenticates the staged main NSO and returns the
// deterministic 60 Hz timing patch. It fails closed on any identity, layout,
// overlap or byte-identity mismatch.
func BuildFPS60ExeFSPatch(cfg Config) (*ExeFSFPSPatch, []byte, error) {
	mainPath := filepath.Join(cfg.SourceRoot, "exefs", fps60Module)
	data, err := os.ReadFile(mainPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read exefs/%s: %w", fps60Module, err)
	}
	if err := authenticateFPS60Image(data); err != nil {
		return nil, nil, err
	}
	repls := fps60Replacements()
	if err := validateFPS60Plan(repls); err != nil {
		return nil, nil, err
	}
	if overlaps := fps60VoiceOverlap(repls); len(overlaps) != 0 {
		return nil, nil, fmt.Errorf("60 Hz plan overlaps voice records: %s", strings.Join(overlaps, "; "))
	}
	patchData := buildFPS60IPS(repls)
	sum := sha256.Sum256(patchData)
	if got := hex.EncodeToString(sum[:]); got != fps60ArtifactSHA256 {
		return nil, nil, fmt.Errorf("60 Hz artifact SHA-256 = %s, want %s", got, fps60ArtifactSHA256)
	}
	targets := make([]ExeFSFPSTarget, 0, len(repls))
	for _, r := range repls {
		targets = append(targets, ExeFSFPSTarget{
			Name:        r.name,
			Role:        r.role,
			Function:    r.function,
			VirtualAddr: r.vaddr,
			ArchiveOff:  fps60UncompressedOff + r.vaddr,
			Original:    hex.EncodeToString(r.original),
			Replacement: hex.EncodeToString(r.repl),
			Instruction: r.instruction,
			Reason:      r.reason,
		})
	}
	return &ExeFSFPSPatch{
		Module:     fps60Module,
		BuildID:    fps60BuildID,
		SourceSHA:  fps60SourceSHA256,
		SourceSize: int64(len(data)),
		Format:     fps60PatchFormat,
		PatchSet:   fps60PatchSet,
		FileName:   fps60BuildIDFile + ".ips",
		SHA256:     hex.EncodeToString(sum[:]),
		Size:       int64(len(patchData)),
		Targets:    targets,
		Notes: "Install as the only build-id-named FPS IPS in its own exefs mod " +
			"layer. The display-rate field is set to 60 unconditionally, so use it " +
			"only at a 60 Hz present rate. The verified configuration fixes the map " +
			"cursor, phase transitions and the systems driven by the display-rate " +
			"field; the dialogue text reveal remains faster than intended.",
	}, patchData, nil
}

// WriteFPSExeFSPatch writes the standalone patch file into dir and verifies the
// written bytes. It does not touch the default package output, BUILD_MANIFEST
// or any TAR.ZST envelope.
func WriteFPSExeFSPatch(dir string, patch *ExeFSFPSPatch, data []byte) (string, error) {
	if patch == nil || len(data) == 0 {
		return "", fmt.Errorf("empty FPS patch")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create FPS patch directory: %w", err)
	}
	dst := filepath.Join(dir, patch.FileName)
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return "", fmt.Errorf("write FPS patch: %w", err)
	}
	written, err := os.ReadFile(dst)
	if err != nil {
		return "", fmt.Errorf("re-read FPS patch: %w", err)
	}
	sum := sha256.Sum256(written)
	if got := hex.EncodeToString(sum[:]); got != patch.SHA256 {
		return "", fmt.Errorf("published FPS patch SHA-256 mismatch: got %s, want %s", got, patch.SHA256)
	}
	return dst, nil
}
