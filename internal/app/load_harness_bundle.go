package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
)

type bundleMetadata struct {
	FormatVersion            int    `json:"formatVersion"`
	SourceCommit             string `json:"sourceCommit"`
	Compatibility            string `json:"compatibility"`
	PreviousExecutableSHA256 string `json:"previousExecutableSHA256"`
	PreviousCompatibility    string `json:"previousCompatibility"`
}

type harnessBundleTransaction struct {
	Receipt  state.HarnessBundle
	Previous string
	Changed  bool
}

// ValidateHarnessBundleOptions rejects incompatible requests before starting VMs.
func ValidateHarnessBundleOptions(m *harnesses.Manifest, opts LoadOptions) error {
	if opts.BundlePath != "" && opts.Rollback {
		return fmt.Errorf("--bundle and --rollback cannot be combined")
	}
	if (opts.BundlePath != "" || opts.Rollback) && m.Bundle == nil {
		return fmt.Errorf("harness %q does not support local bundles", m.Name)
	}
	if opts.Rollback && (opts.Reseed || opts.ForceInstall) {
		return fmt.Errorf("--rollback cannot be combined with --reseed or --force-harness-install")
	}
	return nil
}

// validateHarnessArchive admits resources only, with bounded expansion and no
// links escaping that tree. It runs on the cached bytes that will be uploaded.
func validateHarnessArchive(filename string) (bundleMetadata, error) {
	f, err := os.Open(filename)
	if err != nil {
		return bundleMetadata{}, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return bundleMetadata{}, err
	}
	defer gz.Close()
	r := tar.NewReader(gz)
	var metadata bundleMetadata
	var size int64
	seen := map[string]bool{}
	for count := 0; ; count++ {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return metadata, err
		}
		name := path.Clean(h.Name)
		if count >= 100000 || seen[name] || path.IsAbs(h.Name) || (name != "resources" && !strings.HasPrefix(name, "resources/")) || strings.Contains(h.Name, "\\") {
			return metadata, fmt.Errorf("unsafe bundle path %q", h.Name)
		}
		seen[name] = true
		if h.Mode&07000 != 0 {
			return metadata, fmt.Errorf("unsafe bundle mode on %q", name)
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeRegA, tar.TypeDir:
		case tar.TypeSymlink:
			target := path.Clean(path.Join(path.Dir(name), h.Linkname))
			if path.IsAbs(h.Linkname) || !strings.HasPrefix(target, "resources/") || strings.Contains(h.Linkname, "\\") {
				return metadata, fmt.Errorf("unsafe bundle link %q", name)
			}
		default:
			return metadata, fmt.Errorf("unsupported bundle entry %q", name)
		}
		if h.Size < 0 || h.Size > (2<<30)-size {
			return metadata, fmt.Errorf("bundle expands beyond 2 GiB")
		}
		size += h.Size
		if name == "resources/asb-bundle.json" {
			if h.Typeflag != tar.TypeReg || h.Size > 16384 {
				return metadata, fmt.Errorf("invalid bundle metadata")
			}
			if err := json.NewDecoder(io.LimitReader(r, h.Size)).Decode(&metadata); err != nil {
				return metadata, err
			}
			if metadata.FormatVersion != 1 {
				return metadata, fmt.Errorf("unsupported bundle metadata version")
			}
		}
	}
	if !seen["resources"] && len(seen) == 0 {
		return metadata, fmt.Errorf("empty bundle")
	}
	return metadata, nil
}

func cacheHarnessBundle(root, filename string) (string, string, error) {
	f, err := os.Open(filename)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<30 {
		return "", "", fmt.Errorf("bundle must be a regular file no larger than 1 GiB")
	}
	dir := filepath.Join(root, "harness-bundles")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", "", err
	}
	tmp, err := os.CreateTemp(dir, ".bundle-*")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(tmp, h), f)
	closeErr := tmp.Close()
	if copyErr != nil {
		return "", "", copyErr
	}
	if closeErr != nil {
		return "", "", closeErr
	}
	digest := fmt.Sprintf("%x", h.Sum(nil))
	target := filepath.Join(dir, digest+".tar.gz")
	if err := os.Rename(tmp.Name(), target); err != nil {
		return "", "", err
	}
	return target, digest, nil
}

func (r *RunFlow) prepareHarnessBundle(ctx context.Context, sb *GuestAdapter, st *state.State, m *harnesses.Manifest, opts LoadOptions) (*harnessBundleTransaction, error) {
	if err := ValidateHarnessBundleOptions(m, opts); err != nil {
		return nil, err
	}
	if m.Bundle == nil {
		return nil, nil
	}
	receipt := st.HarnessBundles[m.Name]
	root := m.Bundle.Root
	if err := r.ensureHarnessHome(ctx, sb, root); err != nil {
		return nil, err
	}
	if opts.Rollback {
		if receipt.Previous == "" || receipt.Compatibility == "" || receipt.PreviousCompatibility != receipt.Compatibility {
			return nil, fmt.Errorf("no storage-compatible previous bundle; restore a verified backup before a schema-changing rollback")
		}
		previous := receipt.Current
		receipt.Current, receipt.Previous = receipt.Previous, receipt.Current
		receipt.Compatibility, receipt.PreviousCompatibility = receipt.PreviousCompatibility, receipt.Compatibility
		receipt.Archive, receipt.PreviousArchive = receipt.PreviousArchive, receipt.Archive
		receipt.SHA256, receipt.PreviousSHA256 = receipt.PreviousSHA256, receipt.SHA256
		if err := setHarnessBundleTarget(ctx, sb, root, receipt.Current); err != nil {
			return nil, err
		}
		return &harnessBundleTransaction{Receipt: receipt, Previous: previous, Changed: true}, nil
	}
	if opts.BundlePath == "" && receipt.Current != "" && st.Harnesses[m.Name] == st.VMS.Sandbox.Name && !opts.ForceInstall {
		return &harnessBundleTransaction{Receipt: receipt}, nil
	}
	archive := opts.BundlePath
	if archive == "" {
		archive = receipt.Archive
	}
	if archive == "" {
		return nil, fmt.Errorf("harness %q requires a private bundle; run its host build/deploy wrapper or pass --bundle", m.Name)
	}
	cached, digest, err := cacheHarnessBundle(r.Env.StateRoot, archive)
	if err != nil {
		return nil, err
	}
	meta, err := validateHarnessArchive(cached)
	if err != nil {
		return nil, fmt.Errorf("validate bundle: %w", err)
	}
	remote := root + "/.bundle-" + digest + ".tar.gz"
	content, err := os.ReadFile(cached)
	if err != nil {
		return nil, err
	}
	c, err := sb.connect(ctx)
	if err != nil {
		return nil, err
	}
	// Binary payloads bypass pushText's diagnostic content logging.
	err = c.PushFile(ctx, content, remote, guest.PushOpt{Mode: "0600", Owner: "agent:agent", RestrictedHostTmp: true})
	_ = c.Close()
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _, _, _ = sb.execAgent(cleanCtx, "rm -f "+guest.POSIXSingleQuote(remote), 15*time.Second)
	}()
	args := []string{remote, root, digest, m.Bundle.Executable}
	command := "python3 -c " + guest.POSIXSingleQuote(stageHarnessBundlePython)
	for _, arg := range args {
		command += " " + guest.POSIXSingleQuote(arg)
	}
	code, out, stderr, err := sb.execAgent(ctx, command, 2*time.Minute)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("stage bundle (exit %d): %v %s", code, err, stderr)
	}
	var staged struct {
		Release        string `json:"release"`
		Previous       string `json:"previous"`
		PreviousSHA256 string `json:"previousSHA256"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &staged); err != nil {
		return nil, fmt.Errorf("bundle stage response: %w", err)
	}
	verify := strings.ReplaceAll(m.Bundle.Verify, "{release}", guest.POSIXSingleQuote(staged.Release))
	if code, _, stderr, err := sb.execAgent(ctx, verify, m.Bundle.VerificationTimeout()); err != nil || code != 0 {
		return nil, fmt.Errorf("bundle verification (exit %d): %v %s", code, err, stderr)
	}
	previousCompatibility := receipt.Compatibility
	if previousCompatibility == "" && meta.PreviousExecutableSHA256 != "" && meta.PreviousExecutableSHA256 == staged.PreviousSHA256 {
		previousCompatibility = meta.PreviousCompatibility
	}
	if staged.Previous == staged.Release {
		if receipt.Current != staged.Release {
			receipt = state.HarnessBundle{SHA256: digest, Archive: cached, Current: staged.Release, Compatibility: meta.Compatibility}
		}
		receipt.Archive = cached
		return &harnessBundleTransaction{Receipt: receipt}, nil
	}
	if err := setHarnessBundleTarget(ctx, sb, root, staged.Release); err != nil {
		return nil, err
	}
	return &harnessBundleTransaction{Receipt: state.HarnessBundle{SHA256: digest, Archive: cached, Current: staged.Release, Previous: staged.Previous, PreviousArchive: receipt.Archive, PreviousSHA256: receipt.SHA256, Compatibility: meta.Compatibility, PreviousCompatibility: previousCompatibility}, Previous: staged.Previous, Changed: true}, nil
}

func setHarnessBundleTarget(ctx context.Context, sb *GuestAdapter, root, target string) error {
	if !strings.HasPrefix(target, root+"/releases/") || strings.Contains(target, "..") {
		return fmt.Errorf("invalid release target")
	}
	cmd := "python3 -c " + guest.POSIXSingleQuote(activateHarnessBundlePython) + " " + guest.POSIXSingleQuote(root) + " " + guest.POSIXSingleQuote(target)
	code, _, stderr, err := sb.execAgent(ctx, cmd, 30*time.Second)
	if err != nil || code != 0 {
		return fmt.Errorf("activate bundle (exit %d): %v %s", code, err, stderr)
	}
	return nil
}

const activateHarnessBundlePython = `import os,sys,tempfile
root,target=sys.argv[1:]
if not os.path.isdir(target): raise SystemExit("release missing")
if os.path.lexists(root+"/current") and not os.path.islink(root+"/current"):raise SystemExit("current must be a symlink")
fd,tmp=tempfile.mkstemp(prefix=".current-",dir=root);os.close(fd);os.unlink(tmp)
try: os.symlink(target,tmp);os.replace(tmp,root+"/current")
finally:
 if os.path.lexists(tmp):os.unlink(tmp)
`

func (r *RunFlow) restoreHarnessBundle(sb *GuestAdapter, m *harnesses.Manifest, unit string, tx *harnessBundleTransaction) {
	if !tx.Changed {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, _, _, _ = sb.execRoot(ctx, guest.RootBashScriptInvocation("bundle-stop", "systemctl stop "+unit), 30*time.Second)
	if tx.Previous == "" {
		return
	}
	if err := setHarnessBundleTarget(ctx, sb, m.Bundle.Root, tx.Previous); err != nil {
		r.cons().info("previous bundle restore failed: %v", err)
		return
	}
	if tx.Receipt.Compatibility != "" && tx.Receipt.Compatibility == tx.Receipt.PreviousCompatibility {
		_, _, _, _ = sb.execRoot(ctx, guest.RootBashScriptInvocation("bundle-restore", "systemctl restart "+unit), 30*time.Second)
	} else {
		r.cons().info("Previous binary restored; service remains stopped because storage compatibility is unknown.")
	}
}

func (r *RunFlow) verifyRunningHarnessBundle(ctx context.Context, sb *GuestAdapter, m *harnesses.Manifest, unit string, tx *harnessBundleTransaction) error {
	cmd := "pid=$(systemctl show -p MainPID --value " + unit + "); test \"$(readlink -f /proc/$pid/exe)\" = " + guest.POSIXSingleQuote(tx.Receipt.Current+"/"+m.Bundle.Executable)
	code, _, stderr, err := sb.execAgent(ctx, cmd, 15*time.Second)
	if err != nil || code != 0 {
		return fmt.Errorf("running harness executable does not match selected bundle: %v %s", err, stderr)
	}
	return nil
}

const stageHarnessBundlePython = `import hashlib,json,os,posixpath,shutil,sys,tarfile,tempfile
archive,root,digest,executable=sys.argv[1:]
with open(archive,"rb") as f:
 if hashlib.file_digest(f,"sha256").hexdigest()!=digest:raise SystemExit("bundle SHA-256 mismatch")
os.makedirs(root+"/releases",exist_ok=True)
current=root+"/current"
if os.path.lexists(current) and not os.path.islink(current):raise SystemExit("current must be a symlink")
previous=os.path.realpath(current) if os.path.islink(current) else ""
previous_hash=""
if previous and os.path.isfile(previous+"/"+executable):
 with open(previous+"/"+executable,"rb") as f:previous_hash=hashlib.file_digest(f,"sha256").hexdigest()
release=root+"/releases/fork-"+digest
if not os.path.exists(release):
 stage=tempfile.mkdtemp(prefix=".stage-",dir=root+"/releases")
 try:
  with tarfile.open(archive,"r:gz") as tar:
   total=0;seen=set()
   for member in tar.getmembers():
    name=posixpath.normpath(member.name);total+=member.size
    if name in seen or len(seen)>=100000 or total>2*1024**3 or member.name.startswith("/") or "\\" in member.name or (name!="resources" and not name.startswith("resources/")):raise SystemExit("unsafe bundle path")
    seen.add(name)
    if member.mode&0o7000:raise SystemExit("unsafe bundle mode")
    if member.issym():
     target=posixpath.normpath(posixpath.join(posixpath.dirname(name),member.linkname))
     if member.linkname.startswith("/") or not target.startswith("resources/"):raise SystemExit("unsafe bundle link")
    elif not (member.isfile() or member.isdir()):raise SystemExit("unsupported bundle entry")
   tar.extractall(stage,filter="data")
  if not os.path.isfile(stage+"/"+executable) or not os.access(stage+"/"+executable,os.X_OK):raise SystemExit("bundle executable missing")
  os.rename(stage,release)
 finally:
  if os.path.exists(stage):shutil.rmtree(stage)
print(json.dumps({"release":release,"previous":previous,"previousSHA256":previous_hash}))
`
