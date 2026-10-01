// Package iso9660 writes minimal ISO 9660 images for cloud-init NoCloud cidata
// seeding (ASB-SPEC §vm-factory 3a). Two forms, per PoC P1 step 2:
//
//   - Plain: ISO9660 level 1 8.3 names ("USER_DAT.;1" for user-data).
//   - RockRidge: same layout + SUSP/Rock Ridge entries preserving original names.
//
// NoCloud requires Rock Ridge: its filenames cannot be represented in 8.3.
//
// Volume label is always "cidata" (cloud-init NoCloud lookup). Files live in
// the root directory — enough for cidata, not a general ISO library.
package iso9660

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

const sectorSize = 2048

// Options controls the image layout.
type Options struct {
	RockRidge bool   // add Rock Ridge NM entries (PoC P1 form (b))
	Label     string // volume label; MUST be "cidata" for NoCloud (validated)
}

// File is one root-directory payload file.
type File struct {
	Name string // long name, e.g. "user-data"
	Path string // host path to read
}

type entry struct {
	isoID  string // ISO 9660 identifier including ;1
	rrName string // Rock Ridge NM value (empty = no RR for this entry)
	data   []byte
	lba    uint32
}

func sectors(n uint32) uint32 {
	if n%sectorSize == 0 {
		return n / sectorSize
	}
	return n/sectorSize + 1
}

// isoName maps "user-data" to level-1 identifier "USER_DAT.".
// Split on the first dot; uppercase; truncate stem to 8, ext to 3 (level 1).
func isoName(long string) string {
	stem, ext := long, ""
	if i := strings.IndexByte(long, '.'); i >= 0 {
		stem, ext = long[:i], long[i+1:]
	}
	up := func(s string) string {
		var b strings.Builder
		for _, r := range strings.ToUpper(s) {
			switch {
			case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
				b.WriteRune(r)
			default:
				b.WriteRune('_')
			}
		}
		return b.String()
	}
	s, e := up(stem), up(ext)
	if len(s) > 8 {
		s = s[:8]
	}
	if len(e) > 3 {
		e = e[:3]
	}
	return s + "." + e
}

func putBE16(b []byte, v uint16) { binary.BigEndian.PutUint16(b, v) }

func putBoth16(b []byte, v uint16) {
	binary.LittleEndian.PutUint16(b, v)
	binary.BigEndian.PutUint16(b[2:], v)
}
func putBoth32(b []byte, v uint32) {
	binary.LittleEndian.PutUint32(b, v)
	binary.BigEndian.PutUint32(b[4:], v)
}

// dirRecord assembles one directory record (with optional Rock Ridge SU area).
func dirRecord(e *entry, lba, size uint32, flags byte, t time.Time, selfByte byte, rockRidge bool) []byte {
	name := string([]byte{selfByte}) // "." = \x00, ".." = \x01, else ISO identifier
	var rrName string
	if e != nil {
		name = e.isoID
		rrName = e.rrName
	}
	rec := make([]byte, 0, 34+len(name)+32)
	rec = append(rec, 0)                      // [0] length, patched
	rec = append(rec, 0)                      // [1] xattr
	rec = append(rec, 0, 0, 0, 0, 0, 0, 0, 0) // [2..9] extent both-endian
	binary.LittleEndian.PutUint32(rec[2:], lba)
	binary.BigEndian.PutUint32(rec[6:], lba)
	rec = append(rec, 0, 0, 0, 0, 0, 0, 0, 0) // [10..17] size both-endian
	binary.LittleEndian.PutUint32(rec[10:], size)
	binary.BigEndian.PutUint32(rec[14:], size)
	// [18..24] 7-byte time
	_, tz := t.Zone()
	rec = append(rec, byte(t.Year()-1900), byte(t.Month()), byte(t.Day()),
		byte(t.Hour()), byte(t.Minute()), byte(t.Second()), byte(tz/(15*60)))
	rec = append(rec, flags, 0, 0) // flags, unit, interleave
	rec = append(rec, 1, 0, 0, 1)  // [28..31] volume sequence both-endian = 1
	rec = append(rec, byte(len(name)))
	rec = append(rec, name...)
	if len(name)%2 == 0 {
		rec = append(rec, 0) // pad record to even
	}
	if rockRidge && e == nil && selfByte == 0 {
		// SUSP must be announced in the root '.' record before Linux reads NM.
		rec = append(rec, 'S', 'P', 7, 1, 0xbe, 0xef, 0)
		rec = append(rec, 'E', 'R', 18, 1, 10, 0, 0, 1)
		rec = append(rec, "IEEE_P1282"...)
	}
	if rrName != "" {
		// Rock Ridge in the SU area: RR (presence) + NM (long name).
		rec = append(rec, 'R', 'R', 5, 1, 0x08) // flags bit3: NM present
		nm := make([]byte, 0, 5+len(rrName))
		nm = append(nm, 'N', 'M', byte(5+len(rrName)), 1, 0)
		nm = append(nm, rrName...)
		rec = append(rec, nm...)
	}
	if len(rec)%2 != 0 {
		rec = append(rec, 0)
	}
	rec[0] = byte(len(rec))
	return rec
}

// Build writes the ISO to w.
func Build(files []File, opt Options, w io.Writer) error {
	if opt.Label != "cidata" {
		return fmt.Errorf("volume label must be \"cidata\" for NoCloud, got %q", opt.Label)
	}
	if len(files) == 0 {
		return fmt.Errorf("no cidata files")
	}
	now := time.Now().UTC()

	entries := make([]*entry, 0, len(files))
	seen := make(map[string]bool)
	for _, f := range files {
		if f.Name == "" || f.Name == "." || f.Name == ".." || strings.ContainsAny(f.Name, "/\\\x00") || len(f.Name) > 180 {
			return fmt.Errorf("invalid root filename %q", f.Name)
		}
		id := isoName(f.Name) + ";1"
		if seen[id] {
			return fmt.Errorf("duplicate ISO identifier %q", id)
		}
		seen[id] = true
		b, err := os.ReadFile(f.Path)
		if err != nil {
			return fmt.Errorf("cidata file %s: %w", f.Name, err)
		}
		rr := ""
		if opt.RockRidge {
			rr = f.Name
		}
		entries = append(entries, &entry{isoID: id, rrName: rr, data: b})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].isoID < entries[j].isoID })

	// Layout: 0..15 system area, 16 PVD, 17 terminator, 18.. path tables (L, M),
	// root dir records, file extents.
	const pvdSector = 16
	const termSector = 17
	ptSector := uint32(18)
	ptBytes := 10 // root record: len+attr+ext(4)+parent(2)+id(1)+pad
	ptLen := uint32(ptBytes)
	ptSectors := sectors(ptLen)
	rootDirSector := ptSector + ptSectors*2 // L then M each ptSectors
	rootDirSize := uint32(sectorSize)

	next := rootDirSector + 1
	for _, e := range entries {
		e.lba = next
		next += sectors(uint32(len(e.data)))
	}
	total := next

	img := make([]byte, int64(total)*sectorSize)

	// --- PVD ------------------------------------------------------------------
	pvd := make([]byte, sectorSize)
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	copy(pvd[8:40], padA("ASB-CIDATA-WRITER", 32))
	copy(pvd[40:72], padA(opt.Label, 32))
	putBoth32(pvd[80:], total) // volume space size
	putBoth16(pvd[120:], 1)    // volume set size
	putBoth16(pvd[124:], 1)    // volume sequence
	putBoth16(pvd[128:], sectorSize)
	putBoth32(pvd[132:], ptLen)                               // path table size
	binary.LittleEndian.PutUint32(pvd[140:], ptSector)        // L table
	binary.BigEndian.PutUint32(pvd[148:], ptSector+ptSectors) // M table
	// root directory record @156 (34 bytes)
	copy(pvd[156:190], dirRecord(nil, rootDirSector, rootDirSize, 0x02, now, 0, false))
	copy(pvd[190:813], padA("", 623)) // volume, publisher, preparer and application IDs
	copy(pvd[813:830], isoDate(now))
	copy(pvd[830:847], isoDate(now))
	copy(pvd[847:864], []byte("0000000000000000\x00")) // no expiration
	copy(pvd[864:881], isoDate(now))
	pvd[881] = 1 // file structure version (ECMA-119 offset 881)
	copy(img[pvdSector*sectorSize:(pvdSector+1)*sectorSize], pvd)

	// --- terminator -----------------------------------------------------------
	term := make([]byte, sectorSize)
	term[0] = 255
	copy(term[1:6], "CD001")
	term[6] = 1
	copy(img[termSector*sectorSize:(termSector+1)*sectorSize], term)

	// --- path tables (root record only) ----------------------------------------
	// record: len_id(1)=1 xattr(1)=0 extent(4) parent(2)=1 id(1)="\0" pad(1)
	pt := make([]byte, 10)
	pt[0] = 1 // identifier length (root = "\0")
	binary.LittleEndian.PutUint32(pt[2:], rootDirSector)
	binary.LittleEndian.PutUint16(pt[6:], 1)
	pt[8] = 0 // root identifier
	copy(img[ptSector*sectorSize:ptSector*sectorSize+10], pt)
	ptm := append([]byte(nil), pt...)
	binary.BigEndian.PutUint32(ptm[2:], rootDirSector)
	putBE16(ptm[6:], 1)
	copy(img[(ptSector+ptSectors)*sectorSize:], ptm)

	// --- root directory records -------------------------------------------------
	dir := make([]byte, 0, sectorSize)
	dir = append(dir, dirRecord(nil, rootDirSector, rootDirSize, 0x02, now, 0, opt.RockRidge)...) // "."
	dir = append(dir, dirRecord(nil, rootDirSector, rootDirSize, 0x02, now, 1, false)...)         // ".."
	for _, e := range entries {
		dir = append(dir, dirRecord(e, e.lba, uint32(len(e.data)), 0, now, 0, opt.RockRidge)...)
	}
	if len(dir) > sectorSize {
		return fmt.Errorf("root directory records exceed one sector (%d bytes) — too many cidata files", len(dir))
	}
	copy(img[rootDirSector*sectorSize:], dir)

	// --- file data ---------------------------------------------------------------
	for _, e := range entries {
		copy(img[e.lba*sectorSize:], e.data)
	}

	n, err := w.Write(img)
	if err == nil && n != len(img) {
		return io.ErrShortWrite
	}
	return err
}

func padA(s string, n int) []byte {
	b := []byte(s)
	if len(b) > n {
		b = b[:n]
	}
	return append(b, []byte(strings.Repeat(" ", n-len(b)))...)
}

// isoDate renders ECMA-119 §8.4.26.1 17-byte ASCII datetime.
func isoDate(t time.Time) []byte {
	t = t.UTC()
	return []byte(t.Format("20060102150405") + "00\x00")
}
