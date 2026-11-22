package cli

import (
	"os"
	"path/filepath"
	"sort"
)

// ListSubdirs returns the sorted names of the directory entries under
// root/kind. A missing kind directory is no entries (nil, nil); any other
// read failure is returned. Non-directory entries are skipped.
func ListSubdirs(root, kind string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, kind))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}
