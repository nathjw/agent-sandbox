package iso9660

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Decode the on-disc format at ECMA-119 offsets, independently of the writer.
// These assertions cover faults that prevent blkid and Linux isofs from
// recognizing the label, root directory and Rock Ridge filenames.
func TestNoCloudImage(t *testing.T) {
	dir := t.TempDir()
	payloads := map[string][]byte{
		"user-data":      []byte("#cloud-config\n" + strings.Repeat("# payload spanning sectors\n", 200)),
		"meta-data":      []byte("instance-id: iso-test\n"),
		"network-config": []byte("version: 2\nethernets: {}\n"),
	}
	var files []File
	for name, data := range payloads {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		files = append(files, File{Name: name, Path: path})
	}
	for _, rr := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "rock-ridge"}[rr], func(t *testing.T) {
			var output bytes.Buffer
			if err := Build(files, Options{Label: "cidata", RockRidge: rr}, &output); err != nil {
				t.Fatal(err)
			}
			img := output.Bytes()
			pvd := img[16*2048 : 17*2048]
			if !bytes.Equal(pvd[:7], []byte{1, 'C', 'D', '0', '0', '1', 1}) || pvd[881] != 1 {
				t.Fatal("invalid primary volume descriptor or file structure version")
			}
			if string(pvd[40:72]) != "cidata"+strings.Repeat(" ", 26) {
				t.Fatalf("invalid label padding: %q", pvd[40:72])
			}
			both32 := func(b []byte) uint32 {
				le, be := binary.LittleEndian.Uint32(b), binary.BigEndian.Uint32(b[4:])
				if le != be {
					t.Fatalf("endian mismatch: %d != %d", le, be)
				}
				return le
			}
			if int(both32(pvd[80:]))*2048 != len(img) {
				t.Fatal("wrong volume space size")
			}
			root := pvd[156:190]
			if root[0] != 34 || root[25] != 2 || root[32] != 1 || root[33] != 0 {
				t.Fatal("malformed root directory record")
			}
			if binary.LittleEndian.Uint16(root[28:]) != 1 || binary.BigEndian.Uint16(root[30:]) != 1 {
				t.Fatal("invalid root volume sequence")
			}
			rootLBA, rootSize := both32(root[2:]), both32(root[10:])
			if both32(pvd[132:]) != 10 {
				t.Fatal("root path table must have ten bytes")
			}
			for _, little := range []bool{true, false} {
				var order binary.ByteOrder = binary.BigEndian
				offset := 148
				if little {
					order, offset = binary.LittleEndian, 140
				}
				lba := order.Uint32(pvd[offset:])
				pt := img[lba*2048 : lba*2048+10]
				if pt[0] != 1 || pt[1] != 0 || order.Uint32(pt[2:]) != rootLBA || order.Uint16(pt[6:]) != 1 || pt[8] != 0 || pt[9] != 0 {
					t.Fatal("malformed path table")
				}
			}
			rootData := img[rootLBA*2048 : rootLBA*2048+rootSize]
			found, recordIndex := 0, 0
			for pos := 0; pos < len(rootData) && rootData[pos] != 0; {
				n := int(rootData[pos])
				if n < 34 || n%2 != 0 || pos+n > len(rootData) {
					t.Fatal("invalid record size")
				}
				rec := rootData[pos : pos+n]
				pos += n
				nameLen := int(rec[32])
				if nameLen == 0 || 33+nameLen > n {
					t.Fatal("invalid file identifier length")
				}
				if binary.LittleEndian.Uint16(rec[28:]) != 1 || binary.BigEndian.Uint16(rec[30:]) != 1 {
					t.Fatal("invalid volume sequence")
				}
				name := string(rec[33 : 33+nameLen])
				suOffset := 33 + nameLen
				if suOffset%2 != 0 {
					suOffset++
				}
				su := rec[suOffset:]
				if recordIndex == 0 && rr {
					if len(su) < 25 || !bytes.Equal(su[:7], []byte{'S', 'P', 7, 1, 0xbe, 0xef, 0}) || string(su[7:9]) != "ER" || string(su[15:25]) != "IEEE_P1282" {
						t.Fatal("missing Rock Ridge discovery entries")
					}
				}
				recordIndex++
				if rec[25]&2 != 0 {
					continue
				}
				if !strings.HasSuffix(name, ";1") {
					t.Fatal("missing ISO version suffix")
				}
				if rr {
					if len(su) < 10 || string(su[:2]) != "RR" || su[4]&8 == 0 || string(su[5:7]) != "NM" {
						t.Fatal("missing Rock Ridge name")
					}
					name = string(su[10 : 5+int(su[7])])
				} else {
					for original := range payloads {
						if map[string]string{"user-data": "USER_DAT.;1", "meta-data": "META_DAT.;1", "network-config": "NETWORK_.;1"}[original] == name {
							name = original
							break
						}
					}
				}
				want, ok := payloads[name]
				if !ok {
					t.Fatalf("unexpected name %q", name)
				}
				lba, size := both32(rec[2:]), both32(rec[10:])
				if !bytes.Equal(img[lba*2048:lba*2048+size], want) {
					t.Fatalf("wrong payload for %s", name)
				}
				found++
			}
			if found != len(payloads) {
				t.Fatalf("found %d payload files", found)
			}
		})
	}
}

func TestValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		files []File
		opt   Options
		want  string
	}{
		{name: "label", files: []File{{Name: "user-data", Path: path}}, opt: Options{Label: "wrong"}, want: "volume label"},
		{name: "empty", opt: Options{Label: "cidata"}, want: "no cidata files"},
		{name: "slash", files: []File{{Name: "bad/name", Path: path}}, opt: Options{Label: "cidata"}, want: "invalid root filename"},
		{
			name: "level-one-collision",
			files: []File{
				{Name: "network-config", Path: path},
				{Name: "network_config", Path: path},
			},
			opt:  Options{Label: "cidata", RockRidge: true},
			want: "duplicate ISO identifier",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Build(tc.files, tc.opt, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Build() error = %v, want substring %q", err, tc.want)
			}
		})
	}
}
