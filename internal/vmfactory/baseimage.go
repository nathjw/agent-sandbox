package vmfactory

// Base image acquisition (§vm-factory "Base image"): download
// noble-server-cloudimg-amd64.img (qcow2 despite the suffix), verify it
// against the published SHA256SUMS, convert ONCE to a dynamic VHDX via
// qemu-img, and leave the output at ~/.asb/base/noble-server-cloudimg-amd64.vhdx.
// A present VHDX ⇒ no-op, so the first run sets everything up and every later
// build/clone is idempotent. qemu-img remains a first-build host prerequisite
// (the CLI owns the invocation, not the converter).

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// BaseImageSourceURL is the Noble cloud image (qcow2 despite the .img suffix).
const BaseImageSourceURL = "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img"

// BaseImageSumsURL is the published checksum list for the same directory.
const BaseImageSumsURL = "https://cloud-images.ubuntu.com/noble/current/SHA256SUMS"

// baseImageSourceName is the entry looked up in SHA256SUMS.
const baseImageSourceName = "noble-server-cloudimg-amd64.img"

// baseHTTPClient has NO total timeout (a ~600 MB fetch on a slow link must
// not be cut mid-body); the connect/TLS/header phases are bounded instead.
var baseHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	},
}

// EnsureBaseImage makes sure the converted base VHDX exists (§vm-factory).
// status (nullable) receives progress lines. Returns true when the image was
// acquired by this call. The base is NEVER replaced when present — templates
// and clones are differencing disks whose parents must stay byte-identical.
// To re-acquire: delete the VHDX, then run 'asb build'.
func EnsureBaseImage(ctx context.Context, stateRoot string, status func(string)) (bool, error) {
	if status == nil {
		status = func(string) {}
	}
	vhdx, _ := BaseImagePaths(stateRoot)
	if fileExists(vhdx) {
		return false, nil
	}
	baseDir := filepath.Dir(vhdx)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return false, err
	}
	imgPath := filepath.Join(baseDir, baseImageSourceName)

	// fail fast BEFORE the long download: the converter is a one-time host
	// prerequisite (§vm-factory) and there is no point fetching 600 MB for a
	// conversion that cannot run.
	if _, err := exec.LookPath("qemu-img"); err != nil {
		return false, fmt.Errorf("qemu-img not found on PATH — install QEMU (e.g. 'winget install SoftwareFreedomConservancy.QEMU' or 'choco install qemu'), reopen the shell, and re-run; it is a one-time host prerequisite (§vm-factory)")
	}

	// checksum list FIRST: small, fails fast before the long download
	status("fetching " + BaseImageSumsURL)
	want, err := fetchImageSHA256(ctx)
	if err != nil {
		return false, fmt.Errorf("checksum list: %w", err)
	}

	// download (or reuse a previous partial/complete download); the .part
	// survives network failures for the next run to resume (§03: Range resume)
	if !fileExists(imgPath) {
		if err := downloadResumable(ctx, BaseImageSourceURL, imgPath, status); err != nil {
			return false, fmt.Errorf("download: %w", err)
		}
	}

	status("verifying SHA256 against SHA256SUMS")
	got, err := hashFileSHA256(imgPath)
	if err != nil {
		return false, err
	}
	if !strings.EqualFold(got, want) {
		_ = os.Remove(imgPath) // §vm-factory: delete the source on checksum failure
		return false, fmt.Errorf("SHA256 mismatch for %s: got %s, want %s (source deleted; re-run to retry)",
			baseImageSourceName, got, want)
	}

	// convert to <name>.vhdx.tmp and rename: a crashed conversion must never
	// leave a half-written file at the real path (the next run would skip it)
	tmpVhdx := vhdx + ".tmp"
	status("converting qcow2 → vhdx (qemu-img convert -O vhdx -o subformat=dynamic)")
	if err := convertQcow2ToVhdx(ctx, imgPath, tmpVhdx, status); err != nil {
		_ = os.Remove(tmpVhdx)
		_ = os.Remove(imgPath)
		return false, fmt.Errorf("qemu-img convert: %w", err)
	}
	setSparseFlag(tmpVhdx, status)
	if err := os.Rename(tmpVhdx, vhdx); err != nil {
		_ = os.Remove(tmpVhdx)
		_ = os.Remove(imgPath)
		return false, err
	}
	// sidecar with the VERIFIED source hash (BaseImagePaths reserves the name;
	// lets an operator re-check provenance later)
	_ = os.WriteFile(vhdx+".sha256", []byte(want+"\n"), 0o644)
	_ = os.Remove(imgPath) // the source img is not kept after a successful build
	status("base image ready: " + vhdx)
	return true, nil
}

// fetchImageSHA256 downloads SHA256SUMS and returns the listed hash for the
// cloud image (§vm-factory: verify against the published list).
func fetchImageSHA256(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, BaseImageSumsURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := baseHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: HTTP %d", BaseImageSumsURL, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	want, ok := parseSHA256Sums(raw)
	if !ok {
		return "", fmt.Errorf("%s lists no entry for %s", BaseImageSumsURL, baseImageSourceName)
	}
	return want, nil
}

// parseSHA256Sums extracts the hash for baseImageSourceName from SHA256SUMS
// content ("hash  name" or "hash *name" per the sha256sum -b format).
func parseSHA256Sums(raw []byte) (hash string, ok bool) {
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 2 {
			continue
		}
		if strings.TrimPrefix(f[len(f)-1], "*") == baseImageSourceName {
			return strings.ToLower(f[0]), true
		}
	}
	return "", false
}

// downloadResumable fetches url to dst: the body lands in dst+".part" and is
// promoted (renamed) onto dst ONLY once complete, so an interrupted run leaves
// either a resumable .part or a complete dst — never a gap. Resume state
// (Range offset + If-Range validator) rides in the .part/.part.etag sidecars.
func downloadResumable(ctx context.Context, url, dst string, status func(string)) error {
	part := dst + ".part"
	if err := downloadToPart(ctx, url, part, status); err != nil {
		return err
	}
	if err := os.Rename(part, dst); err != nil {
		return err
	}
	_ = os.Remove(part + ".etag") // validator consumed with the promotion
	return nil
}

// downloadToPart drives ONE complete pass into part: resume from the existing
// size, restart on a validator mismatch, or detect an already-complete part
// (server 416 + HEAD size match) and skip the network entirely. A stale part
// (remote shrank/changed beyond resume) removes it and restarts clean — the
// recursion is bounded at depth 1 (the retry has offset 0, which cannot 416).
func downloadToPart(ctx context.Context, url, part string, status func(string)) error {
	var offset int64
	etag := ""
	if fi, err := os.Stat(part); err == nil && fi.Size() > 0 {
		offset = fi.Size()
		etag = readPartETag(part)
		status(fmt.Sprintf("resuming download from %d MiB", offset>>20))
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // idempotent after the explicit close in the 416 path

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if etag != "" {
			req.Header.Set("If-Range", etag) // validator mismatch → server falls back to a full 200
		}
	}
	resp, err := baseHTTPClient.Do(req)
	if err != nil {
		return err // keep the part; the next run resumes
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusPartialContent && offset > 0:
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
	case resp.StatusCode == http.StatusOK:
		// fresh start OR the server ignored Range / failed the If-Range
		// check — overwrite the part from zero
		if err := f.Truncate(0); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		offset = 0
		writePartETag(part, resp.Header.Get("ETag"))
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0:
		// Range beyond EOF: the part is complete (offset == remote size) or
		// stale vs a changed/shrunk remote (offset > size). HEAD decides.
		f.Close()
		size, herr := remoteSize(ctx, url)
		if herr != nil {
			return herr
		}
		if offset == size {
			status("partial download already complete — skipping the download")
			return nil // caller promotes the part
		}
		status("stale partial download (remote image changed) — restarting")
		_ = os.Remove(part)
		removePartETag(part)
		return downloadToPart(ctx, url, part, status)
	default:
		return fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}

	total := offset + resp.ContentLength // -1 when unknown
	var done int64
	buf := make([]byte, 1<<20)
	lastReport := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if time.Since(lastReport) > 2*time.Second {
				lastReport = time.Now()
				pos := offset + done
				if total > 0 {
					status(fmt.Sprintf("downloading %d/%d MiB (%d%%)", pos>>20, total>>20, pos*100/total))
				} else {
					status(fmt.Sprintf("downloading %d MiB", pos>>20))
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr // keep the part; the next run resumes
		}
	}
	return f.Sync()
}

// remoteSize returns the remote content length via HEAD (416 arbitration).
func remoteSize(ctx context.Context, url string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := baseHTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s: HEAD HTTP %d", url, resp.StatusCode)
	}
	return resp.ContentLength, nil
}

// readPartETag loads the part's If-Range validator ("" = none).
func readPartETag(part string) string {
	raw, err := os.ReadFile(part + ".etag")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func writePartETag(part, etag string) {
	if etag == "" {
		return
	}
	_ = os.WriteFile(part+".etag", []byte(etag+"\n"), 0o600)
}

func removePartETag(part string) { _ = os.Remove(part + ".etag") }

// convertQcow2ToVhdx runs qemu-img convert (§vm-factory): qcow2 → dynamic
// VHDX. The -p progress output ((NN.NN/100%) \r-frames) is forwarded through
// status as throttled percent lines; stderr errors keep the last frame.
func convertQcow2ToVhdx(ctx context.Context, src, dst string, status func(string)) error {
	exe, err := exec.LookPath("qemu-img")
	if err != nil {
		return fmt.Errorf("qemu-img not found on PATH — install QEMU (e.g. 'winget install SoftwareFreedomConservancy.QEMU' or 'choco install qemu'), reopen the shell, and re-run; it is a one-time host prerequisite (§vm-factory)")
	}
	cmd := exec.CommandContext(ctx, exe,
		"convert", "-p", "-f", "qcow2", "-O", "vhdx", "-o", "subformat=dynamic", src, dst)
	// -p progress and errors both land on stderr; forward \r-frames as
	// throttled status lines ((42.00/100%) → "converting 42%").
	cmd.Stderr = &progressWriter{status: status, throttle: 2 * time.Second}
	if err := cmd.Run(); err != nil {
		tail.mu.Lock()
		last := tail.val
		tail.mu.Unlock()
		return fmt.Errorf("%w: %s", err, lastProgressLine(last))
	}
	return nil
}

// progressWriter tees qemu-img stderr: \r-separated percent frames are
// forwarded to status (throttled); everything else + the last frame is kept
// for error reporting.
type progressWriter struct {
	status   func(string)
	throttle time.Duration
	buf      strings.Builder // current \r-frame accumulator
	last     string          // last forwarded percent frame
	lastEmit time.Time
	mu       sync.Mutex
}

// tail is the last progress frame of the most recent convert (error context).
var tail struct {
	mu  sync.Mutex
	val string
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	s := w.buf.String()
	w.buf.Reset()
	// qemu-img -p emits "(NN.NN/100%)\r" frames; errors arrive with \n.
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }) {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if strings.Contains(seg, "/100%)") {
			tail.mu.Lock()
			tail.val = seg
			tail.mu.Unlock()
			if time.Since(w.lastEmit) >= w.throttle && seg != w.last {
				w.last = seg
				w.lastEmit = time.Now()
				w.status("converting " + seg)
			}
			continue
		}
		// non-progress stderr (warnings/errors): pass through once
		w.status(seg)
	}
	return len(p), nil
}

// lastProgressLine returns the last non-empty segment of \r-separated
// qemu-img progress output.
func lastProgressLine(s string) string {
	out := ""
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.TrimSpace(seg) != "" {
			out = seg
		}
	}
	return strings.TrimSpace(out)
}

// setSparseFlag marks the VHDX sparse (the base image's allocated clusters are
// tiny relative to its virtual size). Best-effort: fsutil needs elevation and
// the trailing-0 syntax is build-dependent — try both, never fatal.
func setSparseFlag(path string, status func(string)) {
	for _, args := range [][]string{
		{"sparse", "setflag", path, "0"},
		{"sparse", "setflag", path},
	} {
		if err := exec.Command("fsutil", args...).Run(); err == nil {
			status("sparse flag set")
			return
		}
	}
	status("sparse flag not set (non-fatal)")
}
