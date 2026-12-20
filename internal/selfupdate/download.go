package selfupdate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

func download(ctx context.Context, url string, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n == 0 || n > limit {
		return fmt.Errorf("invalid size for %s", url)
	}
	return nil
}

func (u updater) latest(ctx context.Context) (string, error) {
	var version strings.Builder
	if err := download(ctx, u.baseURL+"/latest/download/VERSION", &version, 128); err != nil {
		return "", err
	}
	tag := strings.TrimSpace(version.String())
	if !stable(tag) {
		return "", fmt.Errorf("invalid stable release tag")
	}
	return tag, nil
}

func (u updater) install(ctx context.Context, tag string) error {
	// Pin both requests to the same tag even if "latest" moves mid-update.
	url := u.baseURL + "/download/" + tag + "/" + u.asset
	var checksum strings.Builder
	if err := download(ctx, url+".sha256", &checksum, 256); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(u.executable), ".asb-upgrade-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	hash := sha256.New()
	err = download(ctx, url, io.MultiWriter(f, hash), 128<<20)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if strings.TrimSpace(checksum.String()) != fmt.Sprintf("%x  %s", hash.Sum(nil), u.asset) {
		return fmt.Errorf("SHA-256 mismatch for %s", u.asset)
	}
	if err := os.Chmod(f.Name(), 0755); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		return os.Rename(f.Name(), u.executable)
	}
	return replaceWindows(u.executable, f.Name())
}

func replaceWindows(executable, staged string) error {
	// Windows permits renaming a running executable but blocks overwriting
	// it. Keep the previous image available for rollback until the swap ends.
	old := executable + ".asb-previous-" + rand.Text()
	if err := os.Rename(executable, old); err != nil {
		return err
	}
	if err := os.Rename(staged, executable); err != nil {
		if restoreErr := os.Rename(old, executable); restoreErr != nil {
			return fmt.Errorf("%w (restore %s manually: %v)", err, old, restoreErr)
		}
		return err
	}
	removePreviousImages(executable)
	return nil
}

// A running session can keep an old image mapped. Retry deletion on each
// successful swap, leaving unrelated files and other executables alone.
var backupSuffix = regexp.MustCompile(`^[A-Z2-7]{26,}$`)

func removePreviousImages(executable string) {
	dir, name := filepath.Split(executable)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), name+".asb-previous-")
		if ok && entry.Type().IsRegular() && backupSuffix.MatchString(suffix) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
