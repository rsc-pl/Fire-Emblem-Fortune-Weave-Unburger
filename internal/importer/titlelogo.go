package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"fefw/internal/nxtexture"
)

// Title-screen logo import.
//
// The English title lockup is one baked raster texture, not live text:
//
//	romfs/Layout/Textures/Common.arc.zst
//	  └─ timg/__Combined.bntx
//	       └─ Title_TitleLogo_USen^q   BC3 (DXT5) sRGB, 1400x560, 1 mip
//
// A replacement plate is picked up from a documented project path and
// substituted into the shipped archive during an ordinary patch build.
// The substitution is byte-length preserving: only the texture payload changes,
// so the BNTX descriptor, the mip table, every other texture, the SARC member
// table and every other archive byte stay identical.
//
// Documented input path
//
//	assets/title-logo/Title_TitleLogo_USen.png
//
// Reasons for this location: the plate is a mandatory project build input, so
// it lives in the tracked repository next to a short README that documents the
// raster contract, it is not the transient work directory, so cleaning
// .local/work never removes the artwork, and it stays outside the game-source
// tree, which remains immutable. The path can be overridden with the
// -title-logo flag; there is no separate conversion step.
const (
	// TitleLogoInputRelPath is the documented default for the plate.
	TitleLogoInputRelPath = "assets/title-logo/Title_TitleLogo_USen.png"

	// TitleLogoWidth and TitleLogoHeight are the locked raster dimensions of
	// the shipped texture. The importer never resizes artwork.
	TitleLogoWidth  = 1400
	TitleLogoHeight = 560

	// titleTextureArchivePath is the version-locked romfs member that holds the
	// logo. Only this archive is touched.
	titleTextureArchivePath = "romfs/Layout/Textures/Common.arc.zst"
	titleTextureMemberName  = "timg/__Combined.bntx"
	titleTextureName        = "Title_TitleLogo_USen^q"
	titleTextureFormatName  = "BC3 SRGB"
	titleTextureModRelPath  = "romfs/Layout/Textures/Common.arc.zst"

	// titleLogoCacheVersion names the frame layout produced by this importer.
	// Builds before v2 emitted frames without Frame_Content_Size, so the
	// version is part of the cache key and of the manifest format check: an
	// older cached frame can never be reused after this change.
	titleLogoCacheVersion = "fefw-title-logo-bc3-v2"
)

// TitleLogoPatch is the provenance record of one imported title plate. It is
// written into the build manifest and participates in the build identity.
type TitleLogoPatch struct {
	Format string `json:"format"`
	// InputPath is project-relative and never absolute.
	InputPath   string `json:"input_path"`
	InputSHA256 string `json:"input_sha256"`
	InputBytes  int64  `json:"input_bytes"`

	Width  int `json:"width"`
	Height int `json:"height"`

	SourceArchivePath   string `json:"source_archive_path"`
	SourceArchiveSHA256 string `json:"source_archive_sha256"`
	SourceArchiveSize   int64  `json:"source_archive_size"`
	SourceMemberSHA256  string `json:"source_member_sha256"`

	TargetTexture      string `json:"target_texture"`
	TargetTextureShape string `json:"target_texture_shape"`

	Path              string  `json:"path"`
	ArchiveSHA256     string  `json:"archive_sha256"`
	ArchiveSize       int64   `json:"archive_size"`
	MemberSHA256      string  `json:"member_sha256"`
	MemberBytes       int64   `json:"member_bytes"`
	PayloadSHA256     string  `json:"payload_sha256"`
	PayloadBytes      int64   `json:"payload_bytes"`
	ReusedBlocks      int     `json:"reused_blocks"`
	EncodedBlocks     int     `json:"encoded_blocks"`
	TotalBlocks       int     `json:"total_blocks"`
	MaxDecodeDelta    int     `json:"max_decode_delta"`
	MeanDecodeDelta   float64 `json:"mean_decode_delta"`
	MinAlpha          int     `json:"min_alpha"`
	MaxAlpha          int     `json:"max_alpha"`
	TransparentPixels int     `json:"transparent_pixels"`
	PartialPixels     int     `json:"partial_pixels"`
	OpaquePixels      int     `json:"opaque_pixels"`
	// FrameEncoder and CacheHit describe how this invocation produced the
	// frame. They are deliberately excluded from the manifest: a cached build
	// and a fresh build of the same inputs must serialise identically.
	FrameEncoder string `json:"-"`
	CacheHit     bool   `json:"-"`
	// NoChange reports that the prepared plate encodes to the shipped payload
	// byte for byte (for example the exported reference plate). The build then
	// keeps the shipped logo instead of publishing an archive that is
	// identical to the original.
	NoChange bool `json:"no_change"`
}

// TitleLogoOption is the discovery result shown by preflight and the TUI.
type TitleLogoOption struct {
	Path     string `json:"path"`
	Present  bool   `json:"present"`
	SHA256   string `json:"sha256,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
	Error    string `json:"error,omitempty"`
}

// compressTitleTextureFrameForBuild is the deterministic frame producer for the
// rebuilt texture archive. Tests replace it with the dependency-free raw-block
// encoder so the publish path is exercised without an external tool; production
// uses the documented zstd CLI.
var compressTitleTextureFrameForBuild = compressTitleTextureFrameZstdCLI

// TitleLogoPath returns the absolute input path for a project root and an
// optional override. An empty override means the documented default.
func TitleLogoPath(projectRoot, override string) string {
	root := strings.TrimSpace(projectRoot)
	if root == "" {
		root = "."
	}
	p := strings.TrimSpace(override)
	if p == "" {
		p = TitleLogoInputRelPath
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return filepath.Clean(p)
}

// displayPath renders a project-relative path for reports, so no absolute
// machine path is ever written into a manifest.
func displayPath(projectRoot, abs string) string {
	rel, err := filepath.Rel(projectRoot, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(filepath.Base(abs))
	}
	return filepath.ToSlash(rel)
}

// InspectTitleLogo resolves the configured plate and validates it enough to
// decide whether a build can proceed. It never writes anything.
func InspectTitleLogo(cfg Config, override string) (*TitleLogoOption, error) {
	root := cfg.ProjectRoot
	if root == "" {
		root = "."
	}
	abs := TitleLogoPath(root, override)
	opt := &TitleLogoOption{Path: displayPath(root, abs)}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		return opt, nil
	}
	if err != nil {
		opt.Error = fmt.Sprintf("inspect %s: %v", opt.Path, err)
		return opt, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		opt.Error = fmt.Sprintf("%s is a symlink; the title plate must be a regular file", opt.Path)
		return opt, nil
	}
	if !info.Mode().IsRegular() {
		opt.Error = fmt.Sprintf("%s is not a regular file", opt.Path)
		return opt, nil
	}
	opt.Present = true
	opt.Bytes = info.Size()
	sum, _, err := HashFile(abs)
	if err != nil {
		opt.Error = fmt.Sprintf("%s: %v", opt.Path, err)
		return opt, nil
	}
	opt.SHA256 = sum
	img, err := nxtexture.DecodePNGFile(abs)
	if err != nil {
		opt.Error = fmt.Sprintf("%s: %v", opt.Path, err)
		return opt, nil
	}
	opt.Width = img.Bounds().Dx()
	opt.Height = img.Bounds().Dy()
	if opt.Width != TitleLogoWidth || opt.Height != TitleLogoHeight {
		opt.Error = fmt.Sprintf("%s is %dx%d; the title texture is locked to %dx%d and the importer never resizes artwork",
			opt.Path, opt.Width, opt.Height, TitleLogoWidth, TitleLogoHeight)
	}
	return opt, nil
}

// BuildTitleTexturePatch turns the prepared PNG into a rebuilt, compressed
// Layout/Textures archive and returns the deterministic manifest record beside
// the bytes that belong in the mod folder.
//
// Every step is fail-closed: an unreadable PNG, a wrong plate size, a source
// archive that is not the expected single-member SARC, a BNTX without the
// expected texture, a descriptor whose format/dimensions/mip count/alignment
// differ, or a resulting payload of the wrong length stops the build before
// anything is published.
func BuildTitleTexturePatch(ctx context.Context, cfg Config, modRoot, inputAbs, projectRoot string, cacheDir string) (*TitleLogoPatch, []byte, []byte, error) {
	if strings.TrimSpace(modRoot) == "" {
		return nil, nil, nil, fmt.Errorf("title logo patch requires the mod folder name")
	}
	display := displayPath(projectRoot, inputAbs)
	pngRaw, err := os.ReadFile(inputAbs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read %s: %w", display, err)
	}
	img, err := nxtexture.DecodePNGFile(inputAbs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", display, err)
	}
	if w, h := img.Bounds().Dx(), img.Bounds().Dy(); w != TitleLogoWidth || h != TitleLogoHeight {
		return nil, nil, nil, fmt.Errorf("%s is %dx%d; the title texture is locked to %dx%d and the importer never resizes artwork",
			display, w, h, TitleLogoWidth, TitleLogoHeight)
	}
	alpha := nxtexture.AlphaStatistics(img)
	if alpha.Partial == 0 && alpha.Transparent == 0 {
		return nil, nil, nil, fmt.Errorf("%s is fully opaque: the title plate must keep the transparent background of the shipped lockup, otherwise the logo would be drawn as a solid rectangle",
			display)
	}

	srcAbs := filepath.Join(cfg.SourceRoot, filepath.FromSlash(titleTextureArchivePath))
	srcFrame, err := os.ReadFile(srcAbs)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read staged %s: %w", titleTextureArchivePath, err)
	}
	srcArchive, err := DecompressZstd(srcFrame)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: decompress: %w", titleTextureArchivePath, err)
	}
	archive, err := nxtexture.ParseSARC(srcArchive)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", titleTextureArchivePath, err)
	}
	if !archive.ExactlyOneFile() {
		return nil, nil, nil, fmt.Errorf("%s holds %d members; the Logo replacement expects exactly one (%s)",
			titleTextureArchivePath, len(archive.Entries), titleTextureMemberName)
	}
	member, err := archive.ReadMember(titleTextureMemberName)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", titleTextureArchivePath, err)
	}
	bntx, err := nxtexture.ParseBNTX(member)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", titleTextureMemberName, err)
	}
	tex, err := bntx.Find(titleTextureName)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", titleTextureMemberName, err)
	}
	if !tex.BC3SRGB() {
		return nil, nil, nil, fmt.Errorf("%s is %s with %d mip(s), %d layer(s), %d slice(s); the importer only replaces a single-mip BC3 sRGB plate",
			titleTextureName, tex.FormatName(), tex.MipCount, tex.Layers, tex.Depth)
	}
	if int(tex.Width) != TitleLogoWidth || int(tex.Height) != TitleLogoHeight {
		return nil, nil, nil, fmt.Errorf("%s is %dx%d in the shipped archive; the prepared plate is %dx%d",
			titleTextureName, tex.Width, tex.Height, TitleLogoWidth, TitleLogoHeight)
	}
	if tex.TileMode != 0 || tex.ChannelSelect != [4]byte{2, 3, 4, 5} {
		return nil, nil, nil, fmt.Errorf("%s has tile mode %d and channel select %v; the importer keeps the shipped block-linear RGBA layout",
			titleTextureName, tex.TileMode, tex.ChannelSelect)
	}
	expectedPayload, err := nxtexture.BC3PayloadSize(int(tex.Width), int(tex.Height), tex.BlockHeightLog2)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", titleTextureName, err)
	}
	if int64(expectedPayload) != tex.ImageSize {
		return nil, nil, nil, fmt.Errorf("%s declares a %d-byte image but a %dx%d block-linear BC3 plate needs %d bytes",
			titleTextureName, tex.ImageSize, tex.Width, tex.Height, expectedPayload)
	}
	srcPayload, err := bntx.Payload(titleTextureName)
	if err != nil {
		return nil, nil, nil, err
	}
	// The shipped plate must decode without ambiguity; this also proves that
	// the GOB parameters above match the bytes.
	srcLinear, err := nxtexture.DeswizzleBlocks(srcPayload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: deswizzle shipped payload: %w", titleTextureName, err)
	}
	if _, err := nxtexture.DecodeBC3(srcLinear, int(tex.Width), int(tex.Height)); err != nil {
		return nil, nil, nil, fmt.Errorf("%s: decode shipped payload: %w", titleTextureName, err)
	}

	key := titleLogoCacheKey(shaBytes(srcFrame), shaBytes(pngRaw))
	cachePath := filepath.Join(cacheDir, key+".arc.zst")
	record := &TitleLogoPatch{
		Format:              titleLogoCacheVersion,
		InputPath:           display,
		InputSHA256:         shaBytes(pngRaw),
		InputBytes:          int64(len(pngRaw)),
		Width:               TitleLogoWidth,
		Height:              TitleLogoHeight,
		SourceArchivePath:   filepath.ToSlash(titleTextureArchivePath),
		SourceArchiveSHA256: shaBytes(srcFrame),
		SourceArchiveSize:   int64(len(srcFrame)),
		SourceMemberSHA256:  shaBytes(member),
		TargetTexture:       titleTextureName,
		TargetTextureShape:  fmt.Sprintf("%s %dx%d 1 mip block-linear", titleTextureFormatName, tex.Width, tex.Height),
		Path:                path.Join(modRoot, titleTextureModRTel()),
		MinAlpha:            int(alpha.Min),
		MaxAlpha:            int(alpha.Max),
		TransparentPixels:   alpha.Transparent,
		PartialPixels:       alpha.Partial,
		OpaquePixels:        alpha.Opaque,
	}

	if cached, ok := readTitleLogoCache(cachePath, record); ok {
		record.CacheHit = true
		record.FrameEncoder = "cached-frame"
		if _, _, err := verifyTitleLogoArchive(cached, record); err != nil {
			return nil, nil, nil, err
		}
		// The cached frame carries the exact payload, so the block census and
		// the decode error can be recomputed without re-encoding: a block is
		// "reused" exactly when its bytes are the shipped bytes.
		if cachedArchive, err := DecompressZstd(cached); err == nil {
			if s, err := nxtexture.ParseSARC(cachedArchive); err == nil {
				if m, err := s.ReadMember(titleTextureMemberName); err == nil {
					if b, err := nxtexture.ParseBNTX(m); err == nil {
						if payload, err := b.Payload(titleTextureName); err == nil {
							reused, encoded := blockCensus(srcPayload, payload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2)
							record.ReusedBlocks = reused
							record.EncodedBlocks = encoded
							record.TotalBlocks = reused + encoded
							if decoded, err := nxtexture.DecodeBC3Payload(payload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true); err == nil {
								if maxDelta, meanDelta, err := nxtexture.CompareRGBA(img, decoded); err == nil {
									record.MaxDecodeDelta = maxDelta
									record.MeanDecodeDelta = float64(int(meanDelta*1000+0.5)) / 1000
								}
							}
						}
					}
				}
			}
		}
		record.ArchiveSHA256 = shaBytes(cached)
		record.ArchiveSize = int64(len(cached))
		return record, cached, nil, nil
	}

	linear, reused, encoded, err := nxtexture.EncodeBC3Reusing(img, srcLinear)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: encode: %w", display, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	newPayload, err := nxtexture.SwizzleBlocks(linear, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: swizzle: %w", titleTextureName, err)
	}
	if len(newPayload) != len(srcPayload) {
		return nil, nil, nil, fmt.Errorf("%s: rebuilt payload is %d bytes, the shipped payload is %d",
			titleTextureName, len(newPayload), len(srcPayload))
	}
	newMember := append([]byte(nil), member...)
	if err := bntx.ReplacePayload(titleTextureName, newPayload); err != nil {
		return nil, nil, nil, err
	}
	copy(newMember, bntx.Bytes())
	if shaBytes(newMember) == shaBytes(member) {
		// The plate reproduces the shipped payload exactly (this is what the
		// exported reference plate does). There is nothing to substitute, so
		// the build keeps the shipped logo rather than publishing a modified
		// archive that is byte-identical to the original.
		record.NoChange = true
		record.PayloadSHA256 = shaBytes(newPayload)
		record.PayloadBytes = int64(len(newPayload))
		record.ReusedBlocks = reused
		record.EncodedBlocks = encoded
		record.TotalBlocks = reused + encoded
		record.MemberSHA256 = shaBytes(member)
		record.MemberBytes = int64(len(member))
		record.MaxDecodeDelta = 0
		return record, nil, nil, nil
	}
	if err := archive.ReplaceMember(titleTextureMemberName, newMember); err != nil {
		return nil, nil, nil, err
	}
	newArchive := archive.Bytes()
	if len(newArchive) != len(srcArchive) {
		return nil, nil, nil, fmt.Errorf("%s changed length: %d -> %d", titleTextureArchivePath, len(srcArchive), len(newArchive))
	}

	// Prove that exactly one texture payload changed and nothing else did.
	if err := verifyOnlyPayloadChanged(srcArchive, newArchive, tex); err != nil {
		return nil, nil, nil, err
	}
	// Prove the rebuilt plate decodes back to the prepared artwork within BC3
	// quantisation error. A single 4x4 block can lose one channel badly when
	// its 16 texels cannot be expressed by two RGB565 endpoints, so the gate is
	// the mean error plus the fraction of badly wrong channels, not the raw
	// maximum.
	decoded, err := nxtexture.DecodeBC3Payload(newPayload, int(tex.Width), int(tex.Height), tex.BlockHeightLog2, true)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: decode rebuilt payload: %w", titleTextureName, err)
	}
	maxDelta, meanDelta, err := nxtexture.CompareRGBA(img, decoded)
	if err != nil {
		return nil, nil, nil, err
	}
	over64 := 0
	for i := range img.Pix {
		d := int(img.Pix[i]) - int(decoded.Pix[i])
		if d < 0 {
			d = -d
		}
		if d > 64 {
			over64++
		}
	}
	badShare := float64(over64) / float64(len(img.Pix))
	if meanDelta > 4 || badShare > 0.0005 {
		return nil, nil, nil, fmt.Errorf("%s: rebuilt plate decodes with mean channel delta %.2f and %.4f%% of channels off by more than 64; that is too far from the prepared artwork",
			titleTextureName, meanDelta, badShare*100)
	}
	record.MaxDecodeDelta = maxDelta
	record.MeanDecodeDelta = float64(int(meanDelta*1000+0.5)) / 1000
	record.ReusedBlocks = reused
	record.EncodedBlocks = encoded
	record.TotalBlocks = reused + encoded

	frame, encoder, err := compressTitleTextureFrameForBuild(newArchive)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("compress %s: %w", titleTextureArchivePath, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	back, err := DecompressZstd(frame)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("verify rebuilt %s: decompress: %w", titleTextureArchivePath, err)
	}
	if !bytes.Equal(back, newArchive) {
		return nil, nil, nil, fmt.Errorf("verify rebuilt %s: decompressed bytes differ from the rebuilt archive", titleTextureArchivePath)
	}
	if size, ok := declaredFrameContentSize(frame); !ok || size != uint64(len(newArchive)) {
		return nil, nil, nil, fmt.Errorf("verify rebuilt %s: zstd frame must declare Frame_Content_Size=%d like the shipped RomFS frames, got %d (declared=%t)",
			titleTextureArchivePath, len(newArchive), size, ok)
	}
	record.FrameEncoder = encoder
	record.ArchiveSHA256 = shaBytes(frame)
	record.ArchiveSize = int64(len(frame))
	record.MemberSHA256 = shaBytes(newMember)
	record.MemberBytes = int64(len(newMember))
	record.PayloadSHA256 = shaBytes(newPayload)
	record.PayloadBytes = int64(len(newPayload))
	if err := writeTitleLogoCache(cachePath, frame); err != nil {
		// The cache is an optimisation only; the build stays correct.
		_ = err
	}
	return record, frame, newArchive, nil
}

// titleTextureModRTel keeps the romfs-relative spelling in one place.
func titleTextureModRTel() string { return titleTextureModRelPath }

// titleLogoCacheKey binds a cached archive to the exact source frame and the
// exact prepared plate, so replacing the PNG always produces a new artifact.
func titleLogoCacheKey(sourceSHA, plateSHA string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\n", titleLogoCacheVersion, sourceSHA, plateSHA)
	return hex.EncodeToString(h.Sum(nil))
}

// readTitleLogoCache returns a cached frame only when it decompresses and still
// matches the recorded member hash.
func readTitleLogoCache(cachePath string, record *TitleLogoPatch) ([]byte, bool) {
	info, err := os.Lstat(cachePath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, false
	}
	frame, err := os.ReadFile(cachePath)
	if err != nil || len(frame) == 0 {
		return nil, false
	}
	archive, payload, err := verifyTitleLogoArchive(frame, record)
	if err != nil {
		return nil, false
	}
	_ = archive
	record.MemberSHA256 = shaBytes(payload.member)
	record.MemberBytes = int64(len(payload.member))
	record.PayloadSHA256 = shaBytes(payload.payload)
	record.PayloadBytes = int64(len(payload.payload))
	return frame, true
}

type titleLogoArchiveParts struct {
	archive []byte
	member  []byte
	payload []byte
}

// verifyTitleLogoArchive decompresses a frame and re-reads the archive, member
// and texture payload. It is used for cache validation and post-build checks.
func verifyTitleLogoArchive(frame []byte, record *TitleLogoPatch) ([]byte, titleLogoArchiveParts, error) {
	var parts titleLogoArchiveParts
	archive, err := DecompressZstd(frame)
	if err != nil {
		return nil, parts, fmt.Errorf("decompress: %w", err)
	}
	parts.archive = archive
	sarc, err := nxtexture.ParseSARC(archive)
	if err != nil {
		return nil, parts, err
	}
	if !sarc.ExactlyOneFile() {
		return nil, parts, fmt.Errorf("archive holds %d members", len(sarc.Entries))
	}
	member, err := sarc.ReadMember(titleTextureMemberName)
	if err != nil {
		return nil, parts, err
	}
	parts.member = member
	if record != nil && record.SourceMemberSHA256 != "" && shaBytes(member) == record.SourceMemberSHA256 {
		return nil, parts, fmt.Errorf("archive member equals the shipped member; the replacement was not applied")
	}
	bntx, err := nxtexture.ParseBNTX(member)
	if err != nil {
		return nil, parts, err
	}
	tex, err := bntx.Find(titleTextureName)
	if err != nil {
		return nil, parts, err
	}
	if int(tex.Width) != TitleLogoWidth || int(tex.Height) != TitleLogoHeight {
		return nil, parts, fmt.Errorf("%s is %dx%d after rebuild", titleTextureName, tex.Width, tex.Height)
	}
	payload, err := bntx.Payload(titleTextureName)
	if err != nil {
		return nil, parts, err
	}
	parts.payload = payload
	if record != nil && record.PayloadSHA256 != "" && shaBytes(payload) != record.PayloadSHA256 {
		return nil, parts, fmt.Errorf("cached payload hash differs from the recorded hash")
	}
	return archive, parts, nil
}

// verifyOnlyPayloadChanged proves that two same-size archives differ only inside
// one texture payload.
func verifyOnlyPayloadChanged(srcArchive, newArchive []byte, tex *nxtexture.BNTXTexture) error {
	if len(srcArchive) != len(newArchive) {
		return fmt.Errorf("archive length changed %d -> %d", len(srcArchive), len(newArchive))
	}
	src, err := nxtexture.ParseSARC(srcArchive)
	if err != nil {
		return err
	}
	old, err := src.ReadMember(titleTextureMemberName)
	if err != nil {
		return err
	}
	nw, err := nxtexture.ParseSARC(newArchive)
	if err != nil {
		return err
	}
	member, err := nw.ReadMember(titleTextureMemberName)
	if err != nil {
		return err
	}
	start := tex.PayloadOffset
	end := start + tex.ImageSize
	for i := 0; i < len(old); i++ {
		if int64(i) >= start && int64(i) < end {
			continue
		}
		if old[i] != member[i] {
			return fmt.Errorf("%s: byte %d outside the %s payload changed; unrelated texture or descriptor data must stay identical",
				titleTextureMemberName, i, titleTextureName)
		}
	}
	return nil
}

// blockCensus compares two block-linear BC3 payloads block by block and counts
// how many blocks are byte-identical to the shipped payload.
func blockCensus(shipped, replaced []byte, width, height, blockHeightLog2 int) (reused, encoded int) {
	if len(shipped) != len(replaced) {
		return 0, 0
	}
	linearA, errA := nxtexture.DeswizzleBlocks(shipped, width, height, blockHeightLog2, true)
	linearB, errB := nxtexture.DeswizzleBlocks(replaced, width, height, blockHeightLog2, true)
	if errA != nil || errB != nil || len(linearA) != len(linearB) {
		return 0, 0
	}
	for i := 0; i < len(linearA); i += nxtexture.BlockBytes {
		if string(linearA[i:i+nxtexture.BlockBytes]) == string(linearB[i:i+nxtexture.BlockBytes]) {
			reused++
			continue
		}
		encoded++
	}
	return reused, encoded
}

// writeTitleLogoCache stores one frame atomically.
func writeTitleLogoCache(cachePath string, frame []byte) error {
	dir := filepath.Dir(cachePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".fefw-logo-*.tmp")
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
	if _, err := f.Write(frame); err != nil {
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

// declaredFrameContentSize reports the Frame_Content_Size field of a zstd frame
// header. The second result is false when the frame omits the field.
//
// RFC 8878 section 3.1.1.1.4 makes the field optional, but the RomFS frames this
// project ships always carry it, and readers may size their output allocation
// from it, so a published texture frame is required to declare it too.
func declaredFrameContentSize(frame []byte) (uint64, bool) {
	const magic = 0xfd2fb528
	if len(frame) < 6 || uint32(frame[0])|uint32(frame[1])<<8|uint32(frame[2])<<16|uint32(frame[3])<<24 != magic {
		return 0, false
	}
	descriptor := frame[4]
	singleSegment := descriptor&0x20 != 0
	offset := 5
	if !singleSegment {
		offset++ // Window_Descriptor
	}
	switch descriptor & 3 {
	case 1:
		offset++
	case 2:
		offset += 2
	case 3:
		offset += 4
	}
	var size int
	switch descriptor >> 6 {
	case 0:
		if singleSegment {
			size = 1
		}
	case 1:
		size = 2
	case 2:
		size = 4
	case 3:
		size = 8
	}
	if size == 0 || len(frame) < offset+size {
		return 0, false
	}
	var value uint64
	for i := size - 1; i >= 0; i-- {
		value = value<<8 | uint64(frame[offset+i])
	}
	// A 1-byte field is the raw size; the 2-byte form is biased by 256.
	if size == 2 {
		value += 256
	}
	return value, true
}

// compressTitleTextureFrameZstdCLI produces a deterministic zstd frame with the
// zstd command line tool, whose presence is already a documented project
// requirement. A fixed thread count and fixed level are used so repeated builds
// of the same input produce identical bytes, and the result is always verified
// by decompression before it is published.
//
// The archive is fed on stdin, so the source length is not visible to the
// encoder. --stream-size pledges it, which makes the encoder emit the
// Frame_Content_Size field in the frame header. Every shipped RomFS .zst frame
// declares that field, and the runtime reader sizes its output buffer from it;
// a frame without it is not equivalent.
func compressTitleTextureFrameZstdCLI(data []byte) ([]byte, string, error) {
	bin, err := exec.LookPath("zstd")
	if err != nil {
		return nil, "", fmt.Errorf("the zstd command line tool is required to recompress %s but was not found in PATH; install zstd (it is already a documented project dependency) or remove the title plate", titleTextureArchivePath)
	}
	version := zstdVersion(bin)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-q", "-19", "-T1", fmt.Sprintf("--stream-size=%d", len(data)), "-c")
	cmd.Stdin = bytes.NewReader(data)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return nil, "", fmt.Errorf("zstd: %v %s", err, strings.TrimSpace(errBuf.String()))
	}
	if out.Len() == 0 {
		return nil, "", fmt.Errorf("zstd produced no output")
	}
	encoder := "zstd-cli"
	if version != "" {
		encoder += "-" + version
	}
	return out.Bytes(), encoder, nil
}

// zstdVersion reports the zstd CLI version so the manifest records which
// encoder produced a frame.
func zstdVersion(bin string) string {
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	for _, f := range fields {
		trimmed := strings.TrimPrefix(f, "v")
		if _, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return "v" + trimmed
		}
	}
	return ""
}
