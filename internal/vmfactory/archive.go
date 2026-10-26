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
// SPARSENESS: Kali's disk.raw is a GNU sparse member — 25 GiB logical, ~1 GiB
// of data with 2404 holes. The tar reader expands holes into zero bytes, so the
// extractor writes non-zero chunks at their offsets and SEEKS past all-zero
// chunks, leaving filesystem holes: the result is 25 GiB apparent, ~1 GiB on
// disk. Writing the stream linearly would materialise 25 GiB of zeros.
// (A genuine zero-filled region also becomes a hole — same content, less disk.)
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
		// TypeGNUSparse ('S') is a regular file with holes: Kali's disk.raw.
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA && hdr.Typeflag != tar.TypeGNUSparse {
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
		if err := writeSparse(out, tr); err != nil {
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

// writeSparse copies src into out at increasing offsets, skipping all-zero
// chunks so the destination keeps filesystem holes. The final size is set
// explicitly (a trailing hole has no write to extend the file).
func writeSparse(out *os.File, src io.Reader) error {
	buf := make([]byte, 1<<20)
	var off int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if !allZero(buf[:n]) {
				if _, werr := out.WriteAt(buf[:n], off); werr != nil {
					return werr
				}
			}
			off += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	return out.Truncate(off)
}

// allZero reports whether b is entirely zero bytes.
func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// closeRemove closes a partially written file (nil-safe) and removes it.
func closeRemove(f *os.File, path string) error {
	if f != nil {
		_ = f.Close()
	}
	_ = os.Remove(path)
	return nil
}
