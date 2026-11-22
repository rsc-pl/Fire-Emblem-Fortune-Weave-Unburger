package importer

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// patchZipTime is the fixed timestamp used for every archive entry so that
// identical trees produce identical ZIP bytes.
var patchZipTime = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// hasDetachedLoaderPrefix reports paths that would require a loader root the
// current mod-folder delivery does not use. Both layouts keep romfs/ and exefs/
// inside the edition folder, so these prefixes always indicate a stale or
// foreign archive.
func hasDetachedLoaderPrefix(p string) bool {
	top := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2)[0]
	return top == "atmosphere" || top == "ns2jb-modloader"
}

// buildPatchArchive assembles the ready-to-extract archive from the exact
// published relative paths. The archive contains the changed RomFS resources
// (message banks and the optional voice path table); the manifest and the
// rebuild cache stay outside it.
func buildPatchArchive(modRoot string, built map[string]*builtBank) ([]byte, error) {
	paths := make([]string, 0, len(built))
	for p := range built {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range paths {
		if !safePatchRel(p) {
			zw.Close()
			return nil, fmt.Errorf("unsafe archive path %q", p)
		}
		if built[p].file.Format == "raw" {
			if !isRawModPath(modRoot, p) {
				zw.Close()
				return nil, fmt.Errorf("unsafe raw archive path %q", p)
			}
		} else if !strings.HasPrefix(p, modRoot+"/romfs/Msg/USen/") {
			zw.Close()
			return nil, fmt.Errorf("unsafe archive path %q", p)
		}
		hdr := &zip.FileHeader{
			Name:     p,
			Method:   zip.Store,
			Modified: patchZipTime,
		}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			return nil, err
		}
		if _, err := w.Write(built[p].compress); err != nil {
			zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildFileSetArchive builds a deterministic ZIP containing the exact file set
// at exact relative paths (for example the executable patch at
// <mod folder>/exefs/<build id>.ips). Every path is validated and every entry
// is stored uncompressed so identical inputs produce identical bytes.
func buildFileSetArchive(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		if !safePatchRel(name) {
			return nil, fmt.Errorf("unsafe archive path %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("archive has no files")
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range names {
		hdr := &zip.FileHeader{Name: name, Method: zip.Store, Modified: patchZipTime}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			return nil, err
		}
		if _, err := w.Write(files[name]); err != nil {
			zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// verifyFileSetArchive proves that an archive contains exactly the planned
// paths and bytes, with no directory, symlink, duplicate or foreign entry.
func verifyFileSetArchive(data []byte, want map[string][]byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if len(zr.File) != len(want) {
		return fmt.Errorf("archive has %d entries, expected %d", len(zr.File), len(want))
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		if seen[f.Name] {
			return fmt.Errorf("duplicate archive entry %q", f.Name)
		}
		seen[f.Name] = true
		expected, ok := want[f.Name]
		if !ok || !safePatchRel(f.Name) || hasDetachedLoaderPrefix(f.Name) {
			return fmt.Errorf("unexpected archive entry %q", f.Name)
		}
		info := f.FileInfo()
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		body, err := io.ReadAll(rc)
		closeErr := rc.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if !bytes.Equal(body, expected) {
			return fmt.Errorf("archive entry %q differs from the built plan", f.Name)
		}
	}
	return nil
}

// verifyArchiveMatchesManifest independently cross-checks a published ZIP
// against the manifest file list: entry count, names, compressed hashes and
// sizes, and the permitted romfs/exefs layout. A stale archive from a previous
// build, a foreign entry, a detached loader root or an unsafe path fails closed.
func verifyArchiveMatchesManifest(data []byte, manifest *PatchManifest) error {
	if manifest == nil {
		return fmt.Errorf("manifest is missing")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if len(zr.File) != len(manifest.Files) {
		return fmt.Errorf("archive has %d entries, manifest lists %d", len(zr.File), len(manifest.Files))
	}
	byPath := make(map[string]PatchFile, len(manifest.Files))
	for _, f := range manifest.Files {
		if !safePatchRel(f.Path) || hasDetachedLoaderPrefix(f.Path) {
			return fmt.Errorf("manifest contains an unsafe file path %q", f.Path)
		}
		if _, dup := byPath[f.Path]; dup {
			return fmt.Errorf("manifest lists %q more than once", f.Path)
		}
		byPath[f.Path] = f
	}
	seen := map[string]bool{}
	for _, entry := range zr.File {
		name := entry.Name
		if seen[name] {
			return fmt.Errorf("duplicate archive entry %q", name)
		}
		seen[name] = true
		f, ok := byPath[name]
		if !ok {
			return fmt.Errorf("archive entry %q is not listed in the manifest", name)
		}
		if !safePatchRel(name) || hasDetachedLoaderPrefix(name) {
			return fmt.Errorf("archive entry %q has an unsafe or detached path", name)
		}
		if f.Format == "raw" {
			if !isRawModPath(manifest.ModRoot, name) {
				return fmt.Errorf("raw entry %q is outside the mod folder", name)
			}
		} else if !strings.HasPrefix(name, manifest.ModRoot+"/romfs/Msg/USen/") {
			return fmt.Errorf("entry %q is outside the mod folder's USen romfs layer", name)
		}
		info := entry.FileInfo()
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file", name)
		}
		rc, err := entry.Open()
		if err != nil {
			return err
		}
		body, err := io.ReadAll(rc)
		closeErr := rc.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if int64(len(body)) != f.CompressedSize {
			return fmt.Errorf("entry %q size %d does not match manifest %d", name, len(body), f.CompressedSize)
		}
		if shaBytes(body) != f.CompressedSHA256 {
			return fmt.Errorf("entry %q compressed hash does not match the manifest", name)
		}
	}
	for name := range byPath {
		if !seen[name] {
			return fmt.Errorf("archive is missing manifest entry %q", name)
		}
	}
	return nil
}

// verifyPatchArchive proves that the archive contains exactly the planned
// files, with no directory, symlink, duplicate, absolute or traversing name.
func verifyPatchArchive(data []byte, modRoot string, built map[string]*builtBank) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if len(zr.File) != len(built) {
		return fmt.Errorf("archive has %d entries, expected %d", len(zr.File), len(built))
	}
	seen := map[string]bool{}
	for _, f := range zr.File {
		name := f.Name
		if seen[name] {
			return fmt.Errorf("duplicate archive entry %q", name)
		}
		seen[name] = true
		if !safePatchRel(name) {
			return fmt.Errorf("unsafe archive entry %q", name)
		}
		if hasDetachedLoaderPrefix(name) {
			return fmt.Errorf("archive contains a detached loader path %q", name)
		}
		b, ok := built[name]
		if !ok {
			return fmt.Errorf("archive contains an unplanned file %q", name)
		}
		if b.file.Format == "raw" {
			if !isRawModPath(modRoot, name) {
				return fmt.Errorf("unsafe raw archive entry %q", name)
			}
		} else if !strings.HasPrefix(name, modRoot+"/romfs/Msg/USen/") {
			return fmt.Errorf("unsafe archive entry %q", name)
		}
		info := f.FileInfo()
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file", name)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		body, err := io.ReadAll(rc)
		closeErr := rc.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if !bytes.Equal(body, b.compress) {
			return fmt.Errorf("archive entry %q differs from the built plan", name)
		}
	}
	for name := range built {
		if !seen[name] {
			return fmt.Errorf("archive is missing %q", name)
		}
	}
	return nil
}
