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

// buildPatchArchive assembles the ready-to-extract archive from the exact
// published relative paths. The archive contains only changed RomFS
// resources; the manifest and the rebuild cache stay outside it.
func buildPatchArchive(modRoot string, built map[string]*builtBank) ([]byte, error) {
	paths := make([]string, 0, len(built))
	for p := range built {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range paths {
		if !safePatchRel(p) || !strings.HasPrefix(p, modRoot+"/romfs/Msg/USen/") {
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
		if !safePatchRel(name) || !strings.HasPrefix(name, modRoot+"/romfs/Msg/USen/") {
			return fmt.Errorf("unsafe archive entry %q", name)
		}
		info := f.FileInfo()
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file", name)
		}
		b, ok := built[name]
		if !ok {
			return fmt.Errorf("archive contains an unplanned file %q", name)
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
