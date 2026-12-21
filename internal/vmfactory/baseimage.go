package vmfactory

// Base image acquisition: check the published SHA256SUMS, download
// noble-server-cloudimg-amd64.img (qcow2 despite the suffix) when the listed
// digest is not on disk, verify it, convert it to the backend's base disk
// format (provider PrepareBaseDisk — qcow2 → dynamic VHDX via qemu-img under
// the Hyper-V backend), and leave the output at
// <diskRoot>/base/noble-server-cloudimg-amd64-<sha12>.vhdx beside any older
// generations. Templates parent ONE generation, so acquiring a new image never
// rewrites a file a live template depends on; SweepBaseImages reclaims a
// generation once no template points at it.
//
// qemu-img remains a host prerequisite (the CLI owns the invocation, not the
// converter).

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"asb/internal/distro"
	"asb/internal/hostexec"
)

// BaseImage is one acquired base disk: the converted image plus the upstream
// digest of the source it was built from ("" when the sidecar is missing, as
// on a base acquired before digests were tracked).
type BaseImage struct {
	Path   string
	SHA256 string
	// Distro is the guest distribution this base was acquired for.
	Distro string
	// upstreamCheckedAt records when this build confirmed SHA256 upstream.
	// Local disks used after a failed probe leave it zero.
	upstreamCheckedAt time.Time
}

// BaseNameForDigest is the content-addressed base disk file name for a distro:
// the digest's first 12 hex chars keep several generations side by side, so
// acquiring a new image never touches the file an existing template parents.
func BaseNameForDigest(d distro.Distro, sha string) string {
	short := sha
	if len(short) > 12 {
		short = short[:12]
	}
	return d.Stem + "-" + short + ".vhdx"
}

// BasePathForDigest is the content-addressed base disk path under diskRoot.
func BasePathForDigest(diskRoot string, d distro.Distro, sha string) string {
	return filepath.Join(diskRoot, "base", BaseNameForDigest(d, sha))
}

// LocalBases lists the acquired base disks of ONE distro under diskRoot with
// the digest each sidecar records ("" when the sidecar is absent). Newest first
// by mtime, so an offline build picks the most recently acquired image.
// Distro separation matters: an offline Ubuntu build must never fall back to a
// Kali disk.
func LocalBases(diskRoot string, d distro.Distro) []BaseImage {
	dir := filepath.Join(diskRoot, "base")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	prefix := d.Stem + "-"
	type stamped struct {
		img BaseImage
		mod time.Time
	}
	var found []stamped
	for _, en := range entries {
		name := en.Name()
		if en.IsDir() || !strings.HasSuffix(name, ".vhdx") || strings.HasSuffix(name, ".tmp") {
			continue
		}
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		p := filepath.Join(dir, name)
		fi, err := en.Info()
		if err != nil {
			continue
		}
		found = append(found, stamped{BaseImage{Path: p, SHA256: readBaseSidecar(p), Distro: d.ID}, fi.ModTime()})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].mod.After(found[j].mod) })
	out := make([]BaseImage, 0, len(found))
	for _, f := range found {
		out = append(out, f.img)
	}
	return out
}

// readBaseSidecar reads the verified upstream digest a base disk was built
// from ("" when absent).
func readBaseSidecar(vhdxPath string) string {
	raw, err := os.ReadFile(vhdxPath + ".sha256")
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(raw)))
}

// baseHTTPClient has NO total timeout (a ~600 MB fetch on a slow link must
// not be cut mid-body); the connect/TLS/header phases are bounded instead.
var baseHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	},
}

// EnsureBaseImage resolves the base disk templates should be built from,
// acquiring a newly published one when upstream lists a digest that no local
// base holds. b.Status (nullable) receives progress lines.
//
// The check runs on EVERY build: the upstream SHA256SUMS is ~1 KB, so the
// cost is one small request. When the check fails (offline, DNS blocked) a
// build with a local base continues on the newest local image and says so —
// a base is never re-downloaded because the network is down.
//
// Bases are content-addressed (BasePathForDigest), so acquiring a new image
// writes a NEW file: the base an existing template parents is never rewritten,
// and every older generation stays in place until SweepBaseImages sees no
// template pointing at it. The legacy fixed-name base (BaseImageName) is
// still honoured and is never renamed — Hyper-V parents are recorded by path.
//
// Returns the base to build from, and whether this call acquired it.
func (b *Builder) EnsureBaseImage(ctx context.Context, d distro.Distro) (BaseImage, bool, error) {
	status := b.Status
	if status == nil {
		status = func(string) {}
	}
	baseDir := filepath.Join(b.DiskRoot, "base")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return BaseImage{}, false, err
	}

	status("fetching " + d.ImageBaseURL + "SHA256SUMS")
	want, srcName, fetchErr := FetchRemoteBase(ctx, d)
	if fetchErr != nil {
		if local := LocalBases(b.DiskRoot, d); len(local) > 0 {
			status(fmt.Sprintf("upstream %s check failed (%v) — building from the newest local image %s", d.ID, fetchErr, filepath.Base(local[0].Path)))
			return local[0], false, nil
		}
		return BaseImage{}, false, fmt.Errorf("%s checksum list: %w", d.ID, fetchErr)
	}
	checkedAt := time.Now().UTC()
	// A local base already holding the published digest: nothing to fetch.
	for _, local := range LocalBases(b.DiskRoot, d) {
		if strings.EqualFold(local.SHA256, want) {
			status(d.ID + " base image is current (" + shortDigest(want) + ")")
			local.upstreamCheckedAt = checkedAt
			return local, false, nil
		}
	}

	// fail fast BEFORE the long download: the converter is a one-time host
	// prerequisite and there is no point fetching a base image for a
	// conversion that cannot run.
	if _, err := hostexec.QEMUImg(); err != nil {
		return BaseImage{}, false, err
	}

	// Stage under the digest so a partial download for one image never blocks
	// or corrupts another; .part keeps a failed transfer resumable. Kali's
	// image ships as a tar.xz wrapper, so the staged file is the archive and
	// the disk image is extracted out of it.
	stageStem := filepath.Join(baseDir, strings.TrimSuffix(BaseNameForDigest(d, want), ".vhdx"))
	imgPath := stageStem + ".img"
	if d.Archive != "" {
		archivePath := stageStem + "." + d.Archive
		if !fileExists(archivePath) {
			status("downloading a newly published " + d.Name + " base image (" + shortDigest(want) + ")")
			if err := downloadResumable(ctx, d.ImageURL(srcName), archivePath, status); err != nil {
				return BaseImage{}, false, fmt.Errorf("download: %w", err)
			}
		}
		if !fileExists(imgPath) {
			status("verifying SHA256 against SHA256SUMS")
			got, err := hashFileSHA256(archivePath)
			if err != nil {
				return BaseImage{}, false, err
			}
			if !strings.EqualFold(got, want) {
				_ = os.Remove(archivePath)
				return BaseImage{}, false, fmt.Errorf("SHA256 mismatch for %s: got %s, want %s (source deleted; re-run to retry)", srcName, got, want)
			}
			status("extracting the disk image from " + filepath.Base(archivePath))
			if err := ExtractArchive(archivePath, d.Archive, imgPath); err != nil {
				_ = os.Remove(archivePath)
				_ = os.Remove(imgPath)
				return BaseImage{}, false, fmt.Errorf("extract %s: %w", srcName, err)
			}
			_ = os.Remove(archivePath) // the archive is not kept after extraction
		}
	} else if !fileExists(imgPath) {
		status("downloading a newly published " + d.Name + " base image (" + shortDigest(want) + ")")
		if err := downloadResumable(ctx, d.ImageURL(srcName), imgPath, status); err != nil {
			return BaseImage{}, false, fmt.Errorf("download: %w", err)
		}
	}

	if d.Archive == "" {
		status("verifying SHA256 against SHA256SUMS")
		got, err := hashFileSHA256(imgPath)
		if err != nil {
			return BaseImage{}, false, err
		}
		if !strings.EqualFold(got, want) {
			_ = os.Remove(imgPath) // delete the source on checksum failure
			return BaseImage{}, false, fmt.Errorf("SHA256 mismatch for %s: got %s, want %s (source deleted; re-run to retry)", srcName, got, want)
		}
	}

	// convert to <name>.vhdx.tmp and rename: a crashed conversion must never
	// leave a half-written file at the real path (the next run would skip it).
	// The backend owns convert + sparse flag; the promotion stays here.
	vhdx := BasePathForDigest(b.DiskRoot, d, want)
	tmpVhdx := vhdx + ".tmp"
	status("preparing " + d.ID + " base disk (from the verified image)")
	if err := b.Hyperv.PrepareBaseDisk(ctx, imgPath, tmpVhdx); err != nil {
		_ = os.Remove(tmpVhdx)
		_ = os.Remove(imgPath)
		return BaseImage{}, false, fmt.Errorf("base disk convert: %w", err)
	}
	if err := os.Rename(tmpVhdx, vhdx); err != nil {
		_ = os.Remove(tmpVhdx)
		_ = os.Remove(imgPath)
		return BaseImage{}, false, err
	}
	// sidecar with the VERIFIED source hash: provenance, and the digest lookup
	// LocalBases depends on
	_ = os.WriteFile(vhdx+".sha256", []byte(strings.ToLower(want)+"\n"), 0o644)
	_ = os.Remove(imgPath) // the source image is not kept after a successful build
	status(d.ID + " base image ready: " + filepath.Base(vhdx))
	return BaseImage{
		Path: vhdx, SHA256: strings.ToLower(want), Distro: d.ID,
		upstreamCheckedAt: checkedAt,
	}, true, nil
}

// shortDigest renders a digest for console lines (12 hex chars).
func shortDigest(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// FetchRemoteBase returns the newest published image for a distro: its digest
// and the SHA256SUMS file name (which carries the release version for Kali).
func FetchRemoteBase(ctx context.Context, d distro.Distro) (sha, name string, err error) {
	return fetchRemoteBase(ctx, d)
}

// fetchRemoteBase is the package-level seam tests override.
var fetchRemoteBase = fetchImageFrom

// SetRemoteBaseProbeForTests swaps the upstream probe (tests only; the returned
// func restores the previous probe).
func SetRemoteBaseProbeForTests(fn func(context.Context, distro.Distro) (string, string, error)) func() {
	prev := fetchRemoteBase
	fetchRemoteBase = fn
	return func() { fetchRemoteBase = prev }
}

// fetchImageFrom downloads a distro's SHA256SUMS and returns the digest and
// file name of its newest image.
func fetchImageFrom(ctx context.Context, d distro.Distro) (sha, name string, err error) {
	sumsURL := d.ImageBaseURL + "SHA256SUMS"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := baseHTTPClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("%s: HTTP %d", sumsURL, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	file, want, ok := d.MatchSums(parseSHA256Sums(raw))
	if !ok {
		return "", "", fmt.Errorf("%s lists no entry for %s", sumsURL, d.SumsEntry+d.SumsEntrySuffix)
	}
	return want, file, nil
}

// fetchImageSHA256 downloads SHA256SUMS and returns the listed hash for the
// cloud image (verified against the published list).
// parseSHA256Sums parses SHA256SUMS content ("hash  name" or "hash *name" per
// the sha256sum -b format) into a file name → digest map. Duplicate names keep
// the last entry; malformed lines are skipped.
func parseSHA256Sums(raw []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) < 2 {
			continue
		}
		name := strings.TrimPrefix(f[len(f)-1], "*")
		out[name] = strings.ToLower(f[0])
	}
	return out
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
