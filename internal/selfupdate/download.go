package selfupdate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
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
	client := http.Client{CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || len(via) >= 10 {
			return fmt.Errorf("invalid release redirect")
		}
		return nil
	}}
	resp, err := client.Do(req)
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

func (u updater) assetDigest(ctx context.Context, tag string) (string, error) {
	var data strings.Builder
	if err := download(ctx, u.apiURL+"/tags/"+tag, &data, 1<<20); err != nil {
		return "", err
	}
	var r struct {
		Tag               string `json:"tag_name"`
		Immutable         bool
		Draft, Prerelease *bool
		Assets            []struct{ Name, State, Digest string }
	}
	if json.Unmarshal([]byte(data.String()), &r) != nil || r.Tag != tag || !r.Immutable ||
		r.Draft == nil || *r.Draft || r.Prerelease == nil || *r.Prerelease {
		return "", fmt.Errorf("expected an immutable stable release for %s", tag)
	}
	var digest string
	for _, a := range r.Assets {
		if a.Name == u.asset {
			if digest != "" || a.State != "uploaded" || a.Digest == "" {
				return "", fmt.Errorf("invalid release asset for %s", u.asset)
			}
			digest = a.Digest
		}
	}
	if digest == "" {
		return "", fmt.Errorf("missing GitHub digest for %s", u.asset)
	}
	return digest, nil
}

func (u updater) install(ctx context.Context, tag string) error {
	digest, err := u.assetDigest(ctx, tag)
	if err != nil {
		return err
	}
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
	if digest != fmt.Sprintf("sha256:%x", hash.Sum(nil)) || strings.TrimSpace(checksum.String()) != fmt.Sprintf("%x  %s", hash.Sum(nil), u.asset) {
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
