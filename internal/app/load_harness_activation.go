package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
)

func stopHarness(ctx context.Context, sb *GuestAdapter, unit string) error {
	body := "if [ \"$(systemctl show -p LoadState --value " + unit + ")\" != not-found ]; then systemctl stop " + unit + "; fi"
	if code, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("bundle-stop", body), time.Minute); err != nil || code != 0 {
		return fmt.Errorf("stop %s failed (exit %d): %v", unit, code, err)
	}
	return nil
}

func (r *RunFlow) activateHarnessBundle(ctx context.Context, sb *GuestAdapter, st *state.State, m *harnesses.Manifest, unit string, tx *harnessBundleTransaction, opts LoadOptions) error {
	if !tx.Changed {
		return nil
	}
	if tx.Resume && tx.Receipt.Backup != "" {
		if err := verifyRecoveryBackup(ctx, sb, m, tx.Receipt); err != nil {
			return err
		}
	}
	if err := stopHarness(ctx, sb, unit); err != nil {
		return err
	}
	tx.Started = true
	if (m.Release != nil || m.GuestService) && !tx.Resume {
		backup, err := daemonSnapshot(ctx, sb, m, tx)
		if err != nil {
			return err
		}
		tx.Receipt.Backup = backup
		if backup != "" {
			r.cons().info("verified daemon backup: %s", backup)
		}
	}
	if (m.Release != nil || m.GuestService || m.Tailnet != nil) && !tx.Resume {
		if err := r.recordPendingBundle(st, m.Name, tx.Receipt); err != nil {
			return err
		}
	}
	tx.Switching = true
	return setHarnessBundleTarget(ctx, sb, m.Bundle.Root, tx.Receipt.Current)
}

// Save the candidate before changing current. The last successful receipt
// stays authoritative until the running process passes verification.
func (r *RunFlow) recordPendingBundle(st *state.State, name string, candidate state.HarnessBundle) error {
	if st.HarnessPending == nil {
		st.HarnessPending = map[string]state.HarnessBundle{}
	}
	st.HarnessPending[name] = candidate
	return state.NewStore(r.Env.SandboxDir(st.ID)).SaveHarness(st)
}

func (tx *harnessBundleTransaction) canRestore() bool {
	return tx.Previous != "" && (!tx.Switching && !tx.Resume || tx.Receipt.Compatibility != "" && tx.Receipt.Compatibility == tx.Original.Compatibility)
}

func (r *RunFlow) restoreHarnessBundle(sb *GuestAdapter, st *state.State, m *harnesses.Manifest, unit string, tx *harnessBundleTransaction) error {
	if !tx.Started {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	recovery := func(err error) error {
		if m.Tailnet != nil {
			return fmt.Errorf("retry asb harness %s with this CLI to recover the publisher: %w", m.Name, err)
		}
		return fmt.Errorf("recovery required for %s (verified backup %q): %w", m.Name, tx.Receipt.Backup, err)
	}
	if err := stopHarness(ctx, sb, unit); err != nil {
		return recovery(err)
	}
	if !tx.canRestore() {
		return recovery(fmt.Errorf("service stopped; no storage-compatible previous release"))
	}
	if m.Tailnet != nil {
		if err := tx.verifyPublisherRestore(ctx, m, sb.execAgent); err != nil {
			return recovery(err)
		}
	}
	if err := setHarnessBundleTarget(ctx, sb, m.Bundle.Root, tx.Previous); err != nil {
		return recovery(err)
	}
	if err := pushHarnessUnit(ctx, sb, m, unit); err != nil {
		return recovery(err)
	}
	if code, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("bundle-restore", "systemctl restart "+unit), time.Minute); err != nil || code != 0 {
		return recovery(fmt.Errorf("restart failed (exit %d): %v", code, err))
	}
	if code, _, _, err := sb.execAgent(ctx, m.RenderHealth(m.Port), 30*time.Second); err != nil || code != 0 {
		return recovery(fmt.Errorf("restored service failed health check"))
	}
	restored := &harnessBundleTransaction{Receipt: tx.Original, Changed: true}
	restored.Receipt.Current = tx.Previous
	restored.Receipt.Backup = tx.Receipt.Backup
	if err := r.verifyRunningHarnessBundle(ctx, sb, m, unit, restored); err != nil {
		return recovery(err)
	}
	if m.Release != nil || m.GuestService || m.Tailnet != nil {
		store := state.NewStore(r.Env.SandboxDir(st.ID))
		saved, err := store.Load()
		if err != nil {
			return recovery(err)
		}
		delete(saved.HarnessPending, m.Name)
		if err := store.SaveHarness(saved); err != nil {
			return recovery(err)
		}
	}
	if m.Tailnet != nil {
		return fmt.Errorf("previous publisher restored and verified")
	}
	return fmt.Errorf("previous service restored and verified (backup %q)", tx.Receipt.Backup)
}

func daemonCommand(script string, args ...string) string {
	cmd := "python3 -I -c " + guest.POSIXSingleQuote(script)
	for _, arg := range args {
		cmd += " " + guest.POSIXSingleQuote(arg)
	}
	return cmd
}

func daemonSnapshot(ctx context.Context, sb *GuestAdapter, m *harnesses.Manifest, tx *harnessBundleTransaction) (string, error) {
	data := m.Env["AO_DATA_DIR"]
	cmd := daemonCommand(daemonStatePython, data, tx.Receipt.Current, tx.Original.Current, "backup", tx.Receipt.SHA256, tx.Receipt.Compatibility)
	code, out, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(cmd), 5*time.Minute)
	if err != nil || code != 0 {
		return "", fmt.Errorf("daemon backup failed (exit %d): %v", code, err)
	}
	saved := strings.TrimSpace(out)
	if saved == "fresh" && tx.Original.Current == "" {
		return "", nil
	}
	if !strings.HasPrefix(saved, data+"/private-update-backups/local-deploy-") || strings.ContainsAny(saved, "\n\r") || strings.Contains(saved, "..") {
		return "", fmt.Errorf("missing verified daemon backup")
	}
	return saved, nil
}

func verifyDaemonState(ctx context.Context, sb *GuestAdapter, m *harnesses.Manifest, unit string, tx *harnessBundleTransaction) error {
	if m.Release == nil && !m.GuestService {
		return nil
	}
	saved := ""
	if tx.Changed {
		saved = tx.Receipt.Backup
	}
	cmd := daemonCommand(daemonStatePython, m.Env["AO_DATA_DIR"], tx.Receipt.Current, tx.Receipt.Previous, "verify", saved, unit, fmt.Sprint(m.Port))
	code, out, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(cmd), 45*time.Second)
	if err != nil || code != 0 {
		return fmt.Errorf("daemon readiness or retained pairing verification failed (exit %d): %v", code, err)
	}
	id := strings.TrimSpace(out)
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "\r\n") || tx.Original.HostID != "" && tx.Original.HostID != id || tx.Receipt.HostID != "" && tx.Receipt.HostID != id {
		return fmt.Errorf("paired daemon identity differs from the deployment receipt")
	}
	tx.Receipt.HostID = id
	return nil
}

func verifyRecoveryBackup(ctx context.Context, sb *GuestAdapter, m *harnesses.Manifest, candidate state.HarnessBundle) error {
	cmd := daemonCommand(checkDaemonBackupPython, m.Env["AO_DATA_DIR"], candidate.Backup, candidate.Current, candidate.SHA256, candidate.Compatibility)
	if code, _, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(cmd), 5*time.Minute); err != nil || code != 0 {
		return fmt.Errorf("cannot verify recovery backup %s", candidate.Backup)
	}
	return nil
}

const checkDaemonBackupPython = `import json,sqlite3,sys
from pathlib import Path
data,saved,current,digest,schema=sys.argv[1:]
saved=Path(saved)
if saved.resolve().parent!=Path(data)/"private-update-backups":raise ValueError("unexpected backup path")
planned=json.loads((saved/"manifest.json").read_text())["planned"]
if planned!={"release":current,"sha256":digest,"compatibility":schema}:raise ValueError("unexpected backup plan")
db=sqlite3.connect((saved/"ao.db").as_uri()+"?mode=ro",uri=True)
if db.execute("PRAGMA integrity_check").fetchone()[0]!="ok":raise ValueError("invalid backup")
`

// Import only the stopped-state backup and pairing helpers. No installer,
// service management, GitHub credentials or archive extraction runs here.
// Source builds and the original preview lack the standalone helpers.
const daemonStatePython = `import contextlib,io,json,os,runpy,shutil,sqlite3,subprocess,sys,tempfile
from pathlib import Path
data,current,previous,action,value,extra=sys.argv[1:7]
data=Path(data)
os.umask(0o077)
helper={}
for release in (current,previous):
 path=Path(release)/"resources/install/local-daemon.py"
 if release and path.is_file():
  helper=runpy.run_path(str(path))
  if "backup_data" in helper and "verify_pairings" in helper:break
if action=="backup":
 if not (data/"ao.db").is_file():
  if previous or (data/"mobile").exists():raise ValueError("missing database")
  print("fresh")
  sys.exit()
 planned={"sha256":value,"compatibility":extra,"release":current}
 if "backup_data" in helper:
  with contextlib.redirect_stdout(io.StringIO()):
   saved=helper["backup_data"](data,Path(previous or current),planned)
 else:
  backups=data/"private-update-backups"
  backups.mkdir(mode=0o700,exist_ok=True)
  saved=Path(tempfile.mkdtemp(prefix="local-deploy-",dir=backups))
  with contextlib.closing(sqlite3.connect((data/"ao.db").as_uri()+"?mode=ro",uri=True)) as src,contextlib.closing(sqlite3.connect(saved/"ao.db")) as dest:
   src.backup(dest)
   if dest.execute("PRAGMA integrity_check").fetchone()[0]!="ok":raise ValueError("invalid backup")
  for name in ("mobile","settings.json","config.json","config.yaml","provider-api-keys-device.json","provider-api-keys-device-user.json"):
   if (data/name).is_dir():shutil.copytree(data/name,saved/name)
   elif (data/name).is_file():shutil.copy2(data/name,saved/name)
  (saved/"manifest.json").write_text(json.dumps({"previousRelease":previous,"planned":planned}))
 print(saved)
else:
 exe=Path(current)/"resources/daemon/ao"
 status=json.loads(subprocess.check_output([exe,"status","--json"],env=dict(os.environ,AO_DATA_DIR=str(data)),timeout=10))
 pid=int(subprocess.check_output(["systemctl","show","-p","MainPID","--value",extra]))
 if status["state"]!="ready" or pid<=0 or status["pid"]!=pid or Path(status["dataDir"]).resolve()!=data.resolve() or Path(status["executablePath"]).resolve()!=exe.resolve():raise ValueError("unexpected daemon")
 if value:
  saved=Path(value)
  if not (saved/"manifest.json").is_file() or not (saved/"ao.db").is_file():raise ValueError("missing backup")
  if "verify_pairings" in helper:helper["verify_pairings"](data,saved)
  else:
   def identity(root,name):
    doc=json.loads((root/"mobile"/name).read_text())
    if name=="identity.json":return doc["hostId"]
    if name=="access-devices.json":return sorted((d["id"],d["tokenHash"]) for d in doc["devices"])
    doc.pop("noPublicTunnel",None)
    return doc
   for name in ("identity.json","config.json","access-devices.json"):
    if (saved/"mobile"/name).exists() and identity(saved,name)!=identity(data,name):raise ValueError("pairing changed")
 # The ASB tunnel connects to guest loopback even when remote-host
 # enable binds the authenticated LAN listener. Probe the actual tunnel
 # port directly without following redirects or inheriting proxy settings.
 import http.client
 mobile=data/"mobile"
 config=json.loads((mobile/"config.json").read_text())
 port=int(sys.argv[7])
 if config.get("enabled") is not True or config["lastPort"]!=port:
  raise ValueError("paired listener unavailable on the ASB port")
 def probe(endpoint,expected,headers=None):
  with contextlib.closing(http.client.HTTPConnection("127.0.0.1",port,timeout=3)) as conn:
   conn.request("GET","/api/v1/"+endpoint,headers=headers or {})
   with conn.getresponse() as response:
    if response.status!=expected:raise ValueError("unexpected paired listener response")
    if endpoint=="identity":return json.loads(response.read(4096))
 identity=probe("identity",200)
 host=json.loads((mobile/"identity.json").read_text())["hostId"]
 if not host or identity["hostId"]!=host or type(identity["apiVersion"]) is not int or identity["apiVersion"]!=1:
  raise ValueError("unexpected paired host or API version")
 probe("projects",401)
 if not config.get("requireDeviceCredentials"):
  probe("projects",200,{"Authorization":"Bearer "+config["password"]})
 print(host)
`
