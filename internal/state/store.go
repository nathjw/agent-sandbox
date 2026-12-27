package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// Store persists one sandbox's state.json atomically:
// write→tmp→replace with .bak rotation; parse-failure fallback to .bak;
// cross-process .lock for writes. Reads are lock-free.
type Store struct {
	dir string // ~/.asb/sandboxes/<id>
}

// NewStore returns the store rooted at dir (the sandbox's state dir).
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Path is the primary state file path.
func (s *Store) Path() string { return filepath.Join(s.dir, "state.json") }

func (s *Store) bakPath() string  { return s.Path() + ".bak" }
func (s *Store) tmpPath() string  { return s.Path() + ".tmp" }
func (s *Store) lockPath() string { return s.Path() + ".lock" }

// Exists reports whether a state file (or bak) is present.
func (s *Store) Exists() bool {
	if _, err := os.Stat(s.Path()); err == nil {
		return true
	}
	_, err := os.Stat(s.bakPath())
	return err == nil
}

// Load reads state.json (→ .bak fallback on parse failure).
// Missing → os.ErrNotExist wrapped.
func (s *Store) Load() (*State, error) {
	raw, err := os.ReadFile(s.Path())
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		// fall through to bak attempt for a clean missing-file error
		return nil, fmt.Errorf("%w: %s", os.ErrNotExist, s.Path())
	}
	st, perr := Parse(raw)
	if perr == nil {
		return st, nil
	}
	// parse failure → try .bak
	rawBak, err2 := os.ReadFile(s.bakPath())
	if err2 != nil {
		return nil, fmt.Errorf("state.json unreadable and no .bak: %w", perr)
	}
	st, err3 := Parse(rawBak)
	if err3 != nil {
		return nil, fmt.Errorf("state.json unreadable and .bak corrupt: %w", perr)
	}
	return st, nil
}

// Parse decodes state bytes with the null→empty guards.
func Parse(raw []byte) (*State, error) {
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("parse state.json: %w", err)
	}
	if st.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("state schemaVersion %d, want %d", st.SchemaVersion, SchemaVersion)
	}
	// null → empty slices
	if st.HostServices == nil {
		st.HostServices = []HostService{}
	}
	if st.DirectRules == nil {
		st.DirectRules = []DirectRule{}
	}
	if st.WebSocketGrants == nil {
		st.WebSocketGrants = []WebSocketGrant{}
	}
	if st.Workspaces == nil {
		st.Workspaces = []Workspace{}
	}
	for i := range st.Workspaces {
		if st.Workspaces[i].Agents == nil {
			st.Workspaces[i].Agents = map[string]AgentStamp{}
		}
	}
	if st.Security.SecretBindings == nil {
		st.Security.SecretBindings = []BindingRecord{}
	}
	// null → empty map
	if st.Harnesses == nil {
		st.Harnesses = map[string]string{}
	}
	return &st, nil
}

// Save atomically persists state (serialize → .tmp → replace; previous
// becomes .bak). Takes the cross-process lock.
func (s *Store) Save(st *State) error {
	return s.save(st, false)
}

func publisherRefreshChanged(current, snapshot Refresh) bool {
	return current.PublisherPolicyRevision != snapshot.PublisherPolicyRevision ||
		current.PublisherPolicyPending != snapshot.PublisherPolicyPending
}

// BeginPublisherRefresh serializes publisher changes through the final
// save. Persist uncertainty on the current gateway before either include
// can change. The caller releases the deployment lock even on failure.
func (s *Store) BeginPublisherRefresh(ctx context.Context, st *State) (func(), error) {
	release, err := AcquireFileLockContext(ctx, filepath.Join(s.dir, "publisher.lock"))
	if err != nil {
		return nil, err
	}
	err = withLock(s.lockPath(), func() error {
		current, err := s.Load()
		if err != nil {
			return err
		}
		if current.VMS == nil || st.VMS == nil || current.VMS.Gateway.Name != st.VMS.Gateway.Name ||
			publisherRefreshChanged(current.Refresh, st.Refresh) {
			return errors.New("publisher gateway changed before refresh")
		}
		current.Refresh.PublisherPolicyRevision++
		current.Refresh.PublisherPolicyPending = true
		current.Refresh.AllowlistHash = ""
		current.Security.SecretsHash = ""
		if err := s.saveLocked(current); err != nil {
			return err
		}
		st.Refresh.PublisherPolicyRevision = current.Refresh.PublisherPolicyRevision
		st.Refresh.PublisherPolicyPending = true
		return nil
	})
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// FinishPublisherRefresh commits the applied inventory and clears the
// pending marker in the same replacement of state.json.
func (s *Store) FinishPublisherRefresh(st *State) error {
	return s.save(st, true)
}

func (s *Store) save(st *State, finishPublisher bool) error {
	return withLock(s.lockPath(), func() error {
		current, err := s.Load()
		sameGateway := err == nil && st.VMS != nil && current.VMS != nil && current.VMS.Gateway.Name == st.VMS.Gateway.Name
		if sameGateway && publisherRefreshChanged(current.Refresh, st.Refresh) {
			return errors.New("publisher refresh state changed, reload the sandbox")
		}
		if finishPublisher {
			if !sameGateway || !st.Refresh.PublisherPolicyPending || st.Refresh.AllowlistHash == "" {
				return errors.New("cannot commit an incomplete or replaced publisher policy")
			}
		}
		// A concurrent workspace or provisioning operation can hold a
		// snapshot from before a deployment. Only SaveHarness changes
		// existing bundle receipts and recovery records.
		if err == nil && (len(current.HarnessBundles) > 0 || len(current.HarnessPending) > 0) {
			st.HarnessBundles = current.HarnessBundles
			st.HarnessPending = current.HarnessPending
			st.Harnesses = current.Harnesses
		}
		if finishPublisher {
			st.Refresh.PublisherPolicyPending = false
		}
		if err := s.saveLocked(st); err != nil {
			if finishPublisher {
				st.Refresh.PublisherPolicyPending = true
			}
			return err
		}
		return nil
	})
}

// BeginTemplateUpdate records the original VM names for a retry even if
// teardown only removes one VM. Check and save under the same state lock.
func (s *Store) BeginTemplateUpdate(expected *State) (*State, error) {
	var pending *State
	err := withLock(s.lockPath(), func() error {
		current, err := s.Load()
		if err != nil {
			return err
		}
		if current.VMS == nil || !reflect.DeepEqual(current, expected) {
			return fmt.Errorf("sandbox changed before update; refresh and retry")
		}
		current.Status = StatusProvisioning
		current.VMS.TemplateUpdatePending = true
		if err := s.saveLocked(current); err != nil {
			return err
		}
		pending = current
		return nil
	})
	return pending, err
}

// InvalidateGatewayHashes forces a full policy refresh after an out-of-band
// deployment without overwriting unrelated state or a replacement VM.
func (s *Store) InvalidateGatewayHashes(gateway string) error {
	return withLock(s.lockPath(), func() error {
		st, err := s.Load()
		if err != nil {
			return err
		}
		if st.VMS == nil || st.VMS.Gateway.Name != gateway {
			return fmt.Errorf("gateway changed during OAuth deployment")
		}
		if st.Security.SecretsHash == "" && st.Refresh.AllowlistHash == "" {
			return nil
		}
		st.Security.SecretsHash = ""
		st.Refresh.AllowlistHash = ""
		return s.saveLocked(st)
	})
}

// SaveHarness updates deployment fields on the latest state without reverting
// workspace or VM changes made during a long download. Callers hold harness.lock.
func (s *Store) SaveHarness(st *State) error {
	return withLock(s.lockPath(), func() error {
		current, err := s.Load()
		if err != nil {
			return err
		}
		if st.VMS == nil || current.VMS == nil || st.VMS.Sandbox.Name != current.VMS.Sandbox.Name {
			return fmt.Errorf("sandbox changed during harness deployment")
		}
		current.HarnessBundles = st.HarnessBundles
		current.HarnessPending = st.HarnessPending
		current.Harnesses = st.Harnesses
		return s.saveLocked(current)
	})
}

func (s *Store) saveLocked(st *State) error {
	st.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(s.tmpPath(), raw, 0o600); err != nil {
		return err
	}
	// rotate: previous → .bak via COPY, never rename: the rename moved
	// the primary out first, so a failed final rename left state.json ABSENT
	// (a lock-free concurrent Load holding the file open across the window
	// caused a sharing violation exactly there). Copy keeps the primary in
	// place at all times; .bak staleness is at most one save.
	if raw, err := os.ReadFile(s.Path()); err == nil {
		_ = os.WriteFile(s.bakPath(), raw, 0o600)
	}
	if err := os.Rename(s.tmpPath(), s.Path()); err != nil {
		// the final rename CAN still fail on a concurrent reader (Windows
		// sharing violation) — the primary is intact, so fail WITHOUT having
		// destroyed anything
		return fmt.Errorf("replace state.json: %w", err)
	}
	return nil
}

// LockTimeout / LockPollInterval for the cross-process write lock.
const (
	LockTimeout      = 30 * time.Second
	LockPollInterval = 100 * time.Millisecond
)

// ErrLockTimeout is the lock acquisition failure.
var ErrLockTimeout = errors.New("timed out waiting for the state lock")

// withLock holds the cross-process write lock for the duration of fn:
// CreateFile without sharing (Windows), flock LOCK_EX (POSIX), O_EXCL
// create (exotic GOOS) — each polling 100 ms up to 30 s.
func withLock(path string, fn func() error) error {
	release, err := acquireLock(path)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// AcquireFileLock takes an exclusive host file lock. The operating system
// releases it when its process exits; callers release it after a transaction.
func AcquireFileLock(path string) (func(), error) { return acquireLock(path) }

// TryAcquireFileLock checks an exclusive host lock without waiting. A nil
// release function reports contention; other failures return an error.
func TryAcquireFileLock(path string) (release func(), err error) { return tryAcquireLock(path) }

// AcquireFileLockContext waits for an exclusive host lock until ctx ends.
func AcquireFileLockContext(ctx context.Context, path string) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := tryAcquireLock(path)
		if err != nil {
			return nil, err
		}
		if release != nil {
			return release, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(LockPollInterval):
		}
	}
}
