// Base-image archives: Kali publishes its generic-cloud disk inside a tar.xz,
// so acquisition extracts the disk image before the backend converts it.
package vmfactory

import (
	"archive/tar"
	"fmt"
	"io"
	"os"

	"github.com/ulikunitz/xz"
)

// ExtractArchive extracts the single regular file of a downloaded base-image
// archive into dst. Supported: "tar.xz". Pure Go (no host tar, no xz binary) so
// the same code runs on Windows and Linux.
//
// An archive carrying zero or several regular files is an error: the layout is
// part of the publisher's contract, and silently picking one of several files
// could convert the wrong image.
func ExtractArchive(archivePath, format, dst string) error {
	if format != "tar.xz" {
		return fmt.Errorf("unsupported base-image archive format %q", format)
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := xz.NewReader(f)
	if err != nil {
		return fmt.Errorf("xz: %w", err)
	}
	tr := tar.NewReader(zr)
	var out *os.File
	var members []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = closeRemove(out, dst)
			return fmt.Errorf("tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		members = append(members, hdr.Name)
		if len(members) > 1 {
			_ = closeRemove(out, dst)
			return fmt.Errorf("archive holds %d regular files (%v); expected exactly one disk image", len(members), members)
		}
		out, err = os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, tr); err != nil {
			_ = closeRemove(out, dst)
			return fmt.Errorf("extract %s: %w", hdr.Name, err)
		}
		if err := out.Close(); err != nil {
			_ = os.Remove(dst)
			return err
		}
		out = nil
	}
	if len(members) == 0 {
		return fmt.Errorf("archive holds no regular file (expected the disk image)")
	}
	return nil
}

// closeRemove closes a partially written file (nil-safe) and removes it.
func closeRemove(f *os.File, path string) error {
	if f != nil {
		_ = f.Close()
	}
	_ = os.Remove(path)
	return nil
}
