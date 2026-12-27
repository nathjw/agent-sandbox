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
	"reflect"
	"strings"
	"time"

	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
)

type bundleMetadata struct {
	RuntimeSourceCommit           string
	Profile, Target, ACPSignature string
	Tmux                          map[string]any
	build                         harnesses.BuildInfo
	acp                           struct{ Signature string }
	tmux                          map[string]any
	executableHash                string
	publisherHash                 string
	FormatVersion                 int    `json:"formatVersion"`
	SourceCommit                  string `json:"sourceCommit"`
	Compatibility                 string `json:"compatibility"`
	PreviousExecutableSHA256      string `json:"previousExecutableSHA256"`
	PreviousCompatibility         string `json:"previousCompatibility"`
}

type harnessBundleTransaction struct {
	Receipt                             state.HarnessBundle
	Previous                            string
	Original                            state.HarnessBundle
	Changed, Started, Switching, Resume bool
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
	return inspectHarnessArchive(filename, nil)
}

func inspectHarnessArchive(filename string, release *state.HarnessRelease) (bundleMetadata, error) {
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
	required := map[string]bool{
		"resources/daemon/ao": true, "resources/acp-runtime/node/bin/node": true, "resources/tmux/bin/tmux": true,
		"resources/install/local-daemon.py": false, "resources/install/install-daemon.py": false,
		"resources/acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js":     false,
		"resources/acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/acp-agent.js": false,
	}
	docs := map[string]any{"resources/BUILD_INFO.json": &metadata.build, "resources/asb-bundle.json": &metadata,
		"resources/acp-runtime/.ao-acp-runtime.json": &metadata.acp, "resources/tmux/VERSIONS.json": &metadata.tmux}
	for count := 0; ; count++ {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return metadata, err
		}
		name := path.Clean(h.Name)
		if strings.TrimSuffix(h.Name, "/") != name || count >= 100000 || seen[name] || path.IsAbs(h.Name) || (name != "resources" && !strings.HasPrefix(name, "resources/")) || strings.Contains(h.Name, "\\") {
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
		if name == "resources/daemon/ao" || name == "resources/bin/publisher" && h.Typeflag == tar.TypeReg && h.Mode&0100 != 0 {
			hash := sha256.New()
			if _, err := io.Copy(hash, r); err != nil {
				return metadata, err
			}
			if name == "resources/daemon/ao" {
				metadata.executableHash = fmt.Sprintf("%x", hash.Sum(nil))
			} else {
				metadata.publisherHash = fmt.Sprintf("%x", hash.Sum(nil))
			}
		}
		if release != nil {
			// The initial release layout predates the bare-host update pair.
			if (name == "resources/install/release_feed.py" || name == "resources/install/update-daemon.py") && (h.Typeflag != tar.TypeReg || h.Size == 0) {
				return metadata, fmt.Errorf("invalid release helper %s", name)
			}
			if executable, ok := required[name]; ok {
				if h.Typeflag != tar.TypeReg || h.Size == 0 || executable && h.Mode&0100 == 0 {
					return metadata, fmt.Errorf("invalid daemon file %s", name)
				}
				delete(required, name)
			}
		}
		if doc, ok := docs[name]; ok && (release != nil || name == "resources/asb-bundle.json") {
			if h.Typeflag != tar.TypeReg || h.Size > 65536 {
				return metadata, fmt.Errorf("invalid bundle metadata %s", name)
			}
			data, err := io.ReadAll(r)
			if err != nil || json.Unmarshal(data, doc) != nil {
				return metadata, fmt.Errorf("invalid bundle metadata %s", name)
			}
			if name == "resources/asb-bundle.json" && metadata.FormatVersion != 1 {
				return metadata, fmt.Errorf("unsupported bundle metadata version")
			}
			delete(docs, name)
		}
	}
	if release != nil {
		platform, arch, supported := harnesses.DaemonPlatform(release.Target)
		if !supported {
			return metadata, fmt.Errorf("unsupported daemon target %q", release.Target)
		}
		expected := harnesses.BuildInfo{FormatVersion: 1, Tag: release.Tag, Version: strings.TrimPrefix(release.Tag, "v"), Target: release.Target, SourceCommit: release.SourceCommit, SourceDate: release.SourceDate, SchemaCompatibility: release.Schema}
		if seen["resources/install/release_feed.py"] != seen["resources/install/update-daemon.py"] || len(required) != 0 || len(docs) != 0 {
			return metadata, fmt.Errorf("incomplete Linux daemon layout")
		}
		if metadata.build != expected || metadata.SourceCommit != release.SourceCommit || metadata.RuntimeSourceCommit != release.SourceCommit || metadata.Compatibility != release.Schema || metadata.Target != platform || metadata.Profile != "ao_local" ||
			len(metadata.ACPSignature) != 64 || strings.Trim(metadata.ACPSignature, "0123456789abcdef") != "" || metadata.ACPSignature != metadata.acp.Signature ||
			metadata.tmux["platform"] != "linux" || metadata.tmux["arch"] != arch || !reflect.DeepEqual(metadata.tmux, metadata.Tmux) {
			return metadata, fmt.Errorf("daemon layout, build identity or runtime provenance mismatch")
		}
	}
	if len(seen) == 0 {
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
	tx := &harnessBundleTransaction{Original: receipt}
	sameVM := st.Harnesses[m.Name] == st.VMS.Sandbox.Name
	selected := receipt
	switch {
	case opts.resume:
		tx.Resume = true
		selected = st.HarnessPending[m.Name]
		if selected.Current == "" {
			return nil, fmt.Errorf("missing recovery plan")
		}
	case opts.Rollback:
		if receipt.Previous == "" || receipt.Compatibility == "" || receipt.PreviousCompatibility != receipt.Compatibility {
			return nil, fmt.Errorf("no storage-compatible previous bundle; restore a verified backup before a schema-changing rollback")
		}
		selected = state.HarnessBundle{Current: receipt.Previous, Archive: receipt.PreviousArchive, SHA256: receipt.PreviousSHA256, Compatibility: receipt.PreviousCompatibility, Release: receipt.PreviousRelease}
	case opts.BundlePath != "":
		selected = state.HarnessBundle{Archive: opts.BundlePath}
	case receipt.Current != "" && sameVM && !opts.ForceInstall:
		tx.Receipt = receipt
		return tx, nil
	case receipt.Current == "" && m.Release != nil:
		platform, _, ok := harnesses.DaemonPlatform(m.Release.Target)
		if !ok || platform != "linux/"+GuestArch() {
			return nil, fmt.Errorf("daemon target %q does not match Linux %s guest", m.Release.Target, GuestArch())
		}
		offer, err := m.Release.Resolve(ctx)
		if err != nil {
			return nil, err
		}
		opts.offer = offer
		selected.Release = &offer.Release
	}
	if (opts.Rollback || tx.Resume) && selected.Release == nil && selected.Archive == "" {
		return tx.prepareRetainedBundle(ctx, m.Bundle, selected, sameVM, sb.execAgent)
	}
	var cached, digest string
	var err error
	if selected.Release != nil {
		if m.Release == nil {
			return nil, fmt.Errorf("missing managed release source")
		}
		cached, err = releaseArchive(ctx, r.Env.StateRoot, *m.Release, *selected.Release, opts.offer)
		digest = selected.Release.SHA256
	} else {
		if selected.Archive == "" {
			return nil, fmt.Errorf("harness %q requires a private bundle; run its host build/deploy wrapper or pass --bundle", m.Name)
		}
		cached, digest, err = cacheHarnessBundle(r.Env.StateRoot, selected.Archive)
	}
	if err != nil {
		return nil, err
	}
	if err := validatePreviousDigest(receipt, digest); err != nil {
		return nil, err
	}
	if m.Tailnet != nil && digest != opts.tailnetDigest {
		return nil, fmt.Errorf("publisher archive differs from this CLI's embedded bundle")
	}
	if selected.SHA256 != "" && digest != selected.SHA256 {
		return nil, fmt.Errorf("cached bundle differs from receipt")
	}
	meta, err := inspectHarnessArchive(cached, selected.Release)
	if err != nil {
		return nil, fmt.Errorf("validate bundle: %w", err)
	}
	if m.Name == orchestrator && meta.Target != "" && meta.Target != "linux/"+GuestArch() {
		return nil, fmt.Errorf("bundle target %q does not match Linux %s guest", meta.Target, GuestArch())
	}
	if selected.Compatibility != "" && selected.Compatibility != meta.Compatibility {
		return nil, fmt.Errorf("bundle storage compatibility changed")
	}
	if m.Tailnet != nil {
		if meta.publisherHash == "" || meta.Compatibility == "" {
			return nil, fmt.Errorf("missing publisher executable or storage compatibility")
		}
		meta.executableHash = meta.publisherHash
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
	var staged stagedHarnessBundle
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &staged); err != nil {
		return nil, fmt.Errorf("bundle stage response: %w", err)
	}
	if staged.Release != root+"/releases/fork-"+digest || (tx.Resume && selected.Current != staged.Release) {
		return nil, fmt.Errorf("unexpected staged release")
	}
	selected.Current, selected.Archive, selected.SHA256, selected.Compatibility = staged.Release, cached, digest, meta.Compatibility
	selected.ExecutableSHA256 = meta.executableHash
	return tx.verifyStaged(ctx, m, selected, staged, meta, sameVM, opts.offer != nil, sb.execAgent)
}

type stagedHarnessBundle struct {
	Release        string `json:"release"`
	Previous       string `json:"previous"`
	PreviousSHA256 string `json:"previousSHA256"`
}

func (tx *harnessBundleTransaction) verifyStaged(ctx context.Context, m *harnesses.Manifest, selected state.HarnessBundle, staged stagedHarnessBundle, meta bundleMetadata, sameVM, offer bool, run bundleRunner) (*harnessBundleTransaction, error) {
	receipt := tx.Original
	if m.Tailnet != nil {
		// Staging verifies the cached release against every file in the
		// embedded archive. A crash can leave that exact release active
		// before the successful receipt replaces its predecessor.
		switch staged.Previous {
		case selected.Current:
			if staged.PreviousSHA256 != selected.ExecutableSHA256 {
				return nil, fmt.Errorf("active publisher differs from the embedded executable")
			}
			if receipt.Current != selected.Current {
				tx.Switching = true
			}
		case receipt.Current:
			if receipt.ExecutableSHA256 != "" && staged.PreviousSHA256 != receipt.ExecutableSHA256 {
				return nil, fmt.Errorf("active publisher differs from its receipt")
			}
		default:
			if sameVM || staged.Previous != "" {
				return nil, fmt.Errorf("unexpected active publisher release")
			}
		}
	} else if err := tx.validateActiveBundle(staged.Previous, selected, sameVM); err != nil {
		return nil, err
	}
	verify := strings.ReplaceAll(m.Bundle.Verify, "{release}", guest.POSIXSingleQuote(staged.Release))
	if selected.Release != nil {
		rel := selected.Release
		expected := strings.TrimPrefix(rel.Tag, "v") + " commit " + rel.SourceCommit + " built " + rel.SourceDate
		exe := guest.POSIXSingleQuote(staged.Release + "/" + m.Bundle.Executable)
		verify = `test "$(` + exe + ` version)" = ` + guest.POSIXSingleQuote(expected) + " && " + verify
	}
	if code, _, stderr, err := run(ctx, verify, m.Bundle.VerificationTimeout()); err != nil || code != 0 {
		return nil, fmt.Errorf("bundle verification (exit %d): %v %s", code, err, stderr)
	}
	tx.Previous = staged.Previous
	tx.Changed = staged.Previous != staged.Release || tx.Resume || offer || tx.Switching
	if tx.Resume || tx.Switching {
		tx.Previous = receipt.Current
	}
	if !tx.Resume && receipt.Current != staged.Release {
		if receipt.Current == "" && m.Tailnet == nil {
			receipt.Current = staged.Previous
			receipt.ExecutableSHA256 = staged.PreviousSHA256
			if meta.PreviousExecutableSHA256 != "" && meta.PreviousExecutableSHA256 == staged.PreviousSHA256 {
				receipt.Compatibility = meta.PreviousCompatibility
			}
		}
		selected = nextReceipt(receipt, selected)
	} else if !tx.Resume {
		// Reinstalling identical bytes retains rollback history. Explicit
		// --bundle still pins a previously managed archive.
		receipt.Archive = selected.Archive
		receipt.Release = selected.Release
		receipt.ExecutableSHA256 = selected.ExecutableSHA256
		selected = receipt
	}
	tx.Receipt = selected
	return tx, nil
}

type bundleRunner func(context.Context, string, time.Duration) (int, string, string, error)

// Legacy deployments can have a compatible previous directory but no host
// archive. Pin its executable before stopping, then repeat the same checks
// on resume without replacing the pending backup or rollback history.
func (tx *harnessBundleTransaction) prepareRetainedBundle(ctx context.Context, bundle *harnesses.BundleSpec, selected state.HarnessBundle, sameVM bool, run bundleRunner) (*harnessBundleTransaction, error) {
	original := tx.Original
	if !sameVM || original.Current == "" || selected.Current != original.Previous ||
		path.Dir(selected.Current) != bundle.Root+"/releases" || path.Clean(selected.Current) != selected.Current || strings.Contains(selected.Current, "..") ||
		original.Compatibility == "" || selected.Compatibility != original.Compatibility || original.PreviousCompatibility != original.Compatibility {
		return nil, fmt.Errorf("retained rollback requires the original VM and storage-compatible previous release")
	}
	if tx.Resume {
		if selected.Previous != original.Current {
			return nil, fmt.Errorf("retained rollback does not match the current receipt")
		}
	} else {
		selected = nextReceipt(original, selected)
	}
	found, err := inspectRetainedBundle(ctx, bundle, selected.Current, run)
	if err != nil {
		return nil, err
	}
	if err := tx.validateActiveBundle(found.Active, selected, sameVM); err != nil {
		return nil, err
	}
	if (original.PreviousExecutableSHA256 != "" && found.SHA256 != original.PreviousExecutableSHA256) ||
		(selected.ExecutableSHA256 != "" && found.SHA256 != selected.ExecutableSHA256) {
		return nil, fmt.Errorf("retained executable differs from deployment receipt")
	}
	verify := strings.ReplaceAll(bundle.Verify, "{release}", guest.POSIXSingleQuote(selected.Current))
	if code, _, _, err := run(ctx, verify, bundle.VerificationTimeout()); err != nil || code != 0 {
		return nil, fmt.Errorf("retained bundle verification (exit %d): %v", code, err)
	}
	selected.ExecutableSHA256 = found.SHA256
	tx.Receipt = selected
	tx.Changed, tx.Previous = true, original.Current
	return tx, nil
}

type retainedBundleIdentity struct{ Active, SHA256 string }

func inspectRetainedBundle(ctx context.Context, bundle *harnesses.BundleSpec, target string, run bundleRunner) (*retainedBundleIdentity, error) {
	cmd := daemonCommand(retainedBundlePython, bundle.Root, target, bundle.Executable)
	code, out, _, err := run(ctx, cmd, 30*time.Second)
	if err != nil || code != 0 {
		return nil, fmt.Errorf("inspect retained release (exit %d): %v", code, err)
	}
	var found retainedBundleIdentity
	if json.Unmarshal([]byte(out), &found) != nil || found.Active == "" || len(found.SHA256) != 64 {
		return nil, fmt.Errorf("invalid retained release identity")
	}
	return &found, nil
}

func (tx *harnessBundleTransaction) verifyPublisherRestore(ctx context.Context, m *harnesses.Manifest, run bundleRunner) error {
	if tx.Previous != tx.Original.Current || tx.Previous != m.Bundle.Root+"/releases/fork-"+tx.Original.SHA256 {
		return fmt.Errorf("previous publisher is untracked")
	}
	found, err := inspectRetainedBundle(ctx, m.Bundle, tx.Previous, run)
	if err != nil {
		return err
	}
	if found.SHA256 != tx.Original.ExecutableSHA256 || (found.Active != tx.Receipt.Current && found.Active != tx.Previous) {
		return fmt.Errorf("retained publisher differs from the deployment receipt")
	}
	return nil
}

const retainedBundlePython = `import hashlib,json,os,sys
from pathlib import Path
root,target,executable=map(Path,sys.argv[1:])
current=root/"current"
exe=target/executable
if not current.is_symlink() or target.resolve(strict=True)!=target or exe.resolve(strict=True)!=exe or not exe.is_file() or not os.access(exe,os.X_OK):
 raise SystemExit("invalid retained bundle")
with exe.open("rb") as stream:
 print(json.dumps({"active":str(current.resolve(strict=True)),"sha256":hashlib.file_digest(stream,"sha256").hexdigest()}))
`

// A local build can migrate storage even when the previous release remains
// the latest stable offer. Apply the same rule to every source of those bytes.
func validatePreviousDigest(receipt state.HarnessBundle, digest string) error {
	if digest != "" && digest == receipt.PreviousSHA256 && (receipt.Compatibility == "" || receipt.Compatibility != receipt.PreviousCompatibility) {
		return fmt.Errorf("previous bundle is not storage-compatible; restore a verified backup before rollback")
	}
	return nil
}

func (tx *harnessBundleTransaction) validateActiveBundle(active string, selected state.HarnessBundle, sameVM bool) error {
	receipt := tx.Original
	if tx.Resume {
		// During an explicit takeover the pending plan is the only record
		// of the local target that current pointed to before the switch.
		previous := receipt.Current
		if previous == "" {
			previous = selected.Previous
		}
		if active != "" && active != previous && active != selected.Current {
			return fmt.Errorf("unexpected active release during recovery")
		}
		return nil
	}
	if receipt.Current == "" && active != "" && selected.Release != nil {
		return fmt.Errorf("cannot replace an untracked local deployment")
	}
	if sameVM && receipt.Current != "" && active != receipt.Current {
		return fmt.Errorf("active bundle differs from the host receipt")
	}
	return nil
}

func nextReceipt(previous, next state.HarnessBundle) state.HarnessBundle {
	next.Previous, next.PreviousSHA256, next.PreviousArchive = previous.Current, previous.SHA256, previous.Archive
	next.PreviousExecutableSHA256 = previous.ExecutableSHA256
	next.PreviousCompatibility, next.PreviousRelease = previous.Compatibility, previous.Release
	return next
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

func (r *RunFlow) verifyRunningHarnessBundle(ctx context.Context, sb *GuestAdapter, m *harnesses.Manifest, unit string, tx *harnessBundleTransaction) error {
	cmd := "pid=$(systemctl show -p MainPID --value " + unit + "); test \"$(readlink -f /proc/$pid/exe)\" = " + guest.POSIXSingleQuote(tx.Receipt.Current+"/"+m.Bundle.Executable)
	link := guest.POSIXSingleQuote(m.Bundle.Root + "/current")
	cmd += ` && test -L ` + link + ` && test "$(readlink -f ` + link + `)" = ` + guest.POSIXSingleQuote(tx.Receipt.Current)
	code, _, stderr, err := sb.execAgent(ctx, cmd, 15*time.Second)
	if err != nil || code != 0 {
		return fmt.Errorf("running harness executable or current link does not match selected bundle: %v %s", err, stderr)
	}
	if tx.Receipt.ExecutableSHA256 != "" {
		cmd = `test "$(sha256sum /proc/$(systemctl show -p MainPID --value ` + unit + `)/exe | cut -d' ' -f1)" = ` + guest.POSIXSingleQuote(tx.Receipt.ExecutableSHA256)
		if code, _, _, err := sb.execAgent(ctx, cmd, 30*time.Second); code != 0 || err != nil {
			return fmt.Errorf("running daemon digest mismatch")
		}
	}
	return verifyDaemonState(ctx, sb, m, unit, tx)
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
if os.path.lexists(release):
 if os.path.islink(release) or not os.path.isdir(release):raise SystemExit("invalid cached release")
 with tarfile.open(archive,"r:gz") as tar:
  for member in tar:
   target=release+"/"+member.name
   if not os.path.realpath(target).startswith(release+"/"):raise SystemExit("invalid cached path")
   if member.isfile():
    with open(target,"rb") as installed,tar.extractfile(member) as expected:
     if hashlib.file_digest(installed,"sha256").digest()!=hashlib.file_digest(expected,"sha256").digest():raise SystemExit("cached release changed")
   if member.issym() and os.readlink(target)!=member.linkname:raise SystemExit("cached symlink changed")
else:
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
