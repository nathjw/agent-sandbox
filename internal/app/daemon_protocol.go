package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
	"golang.org/x/mod/semver"
)

type hostMessage struct {
	Action      string          `json:"action"`
	HostID      string          `json:"hostId"`
	Feed        json.RawMessage `json:"feed,omitempty"`
	Transaction string          `json:"transaction,omitempty"`
	Tag         string          `json:"tag,omitempty"`
	Failure     string          `json:"failure,omitempty"`
	Result      string          `json:"result,omitempty"`
}

type daemonStatus struct {
	HostID, Mode, InstalledTag, OfferedTag, Phase, Transaction, SHA256, RequestID string
	Automatic, AutoUpdateWhenIdle, Forced                                         bool
	CheckedAt                                                                     int64
	CheckState                                                                    string
}

var errConflict = errors.New("daemon update conflict")
var transactionID = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")
var requestID = regexp.MustCompile("^[a-zA-Z0-9_.:-]{1,128}$")

// The guest supplies only a port on its own loopback. No HTTP redirects,
// proxies, SSH forwarding, release access or shell evaluation of responses.
const daemonProtocolPython = `import http.client,json,sys,subprocess,hashlib
from pathlib import Path
data,run,unit,root,exe,digest,body=sys.argv[1:]
msg=json.loads(body)
identity=json.loads((Path(data)/"mobile/identity.json").read_text())
info=json.loads(Path(run).read_text())
pid=int(subprocess.check_output(["systemctl","show","-p","MainPID","--value",unit],timeout=5))
port=info["port"]
if identity["hostId"]!=msg["hostId"] or pid<=0 or pid!=info["pid"] or type(port)!=int or not 0<port<=65535:raise SystemExit(2)
if msg["action"] in ("claim","publish","apply"):
 running=Path("/proc",str(pid),"exe")
 if running.resolve(strict=True)!=Path(exe) or (Path(root)/"current/resources/daemon/ao").resolve(strict=True)!=Path(exe):raise SystemExit(3)
 with running.open("rb") as f:
  if hashlib.file_digest(f,"sha256").hexdigest()!=digest:raise SystemExit(4)
conn=http.client.HTTPConnection("127.0.0.1",port,timeout=22)
conn.request("POST","/internal/daemon-update",body.encode(),{"Content-Type":"application/json"})
res=conn.getresponse()
if res.status==409:raise SystemExit(9)
if res.status!=200:raise SystemExit(5)
raw=res.read(16385)
if len(raw)>16384:raise SystemExit(6)
sys.stdout.buffer.write(raw)`

func daemonRPC(ctx context.Context, sb *GuestAdapter, m *harnesses.Manifest, b state.HarnessBundle, msg hostMessage) (daemonStatus, error) {
	raw, err := json.Marshal(msg)
	if err != nil || len(raw) > 96000 {
		return daemonStatus{}, fmt.Errorf("invalid or oversized daemon control message")
	}
	run := m.Env["AO_RUN_FILE"]
	if run == "" {
		run = "/home/agent/.ao/running.json"
	}
	cmd := daemonCommand(daemonProtocolPython, m.Env["AO_DATA_DIR"], run, daemonUnit, m.Bundle.Root, b.Current+"/"+m.Bundle.Executable, b.ExecutableSHA256, string(raw))
	code, out, _, err := execQuiet(ctx, sb, guest.PlainAgentArgs(cmd), 45*time.Second)
	if err == nil && code == 9 {
		return daemonStatus{}, errConflict
	}
	var s daemonStatus
	if err != nil || code != 0 || len(out) > 16384 || json.Unmarshal([]byte(out), &s) != nil {
		return s, fmt.Errorf("daemon %s unavailable; check managed SSH, installation identity and service (exit %d)", msg.Action, code)
	}
	return s, nil
}

type daemonCoordinator struct {
	expected  *state.HarnessRelease // optional release confirmed in a bulk plan
	j         *daemonJournal
	installed state.HarnessBundle
	now       time.Time
	call      func(context.Context, hostMessage) (daemonStatus, error)
	resolve   func(context.Context, string) (*harnesses.Offer, error)
	deploy    func(context.Context, *harnesses.Offer, func(context.Context, state.HarnessRelease) error) error
	verify    func(context.Context, daemonStatus) (string, error)
}

func (c *daemonCoordinator) send(ctx context.Context, msg hostMessage) (daemonStatus, error) {
	msg.HostID = c.installed.HostID
	s, err := c.call(ctx, msg)
	if err != nil {
		return s, err
	}
	if s.HostID != msg.HostID || s.Mode != "asb" || (s.InstalledTag != c.installed.Release.Tag && !(c.j.Transaction != "" && c.j.Offer != nil && s.InstalledTag == c.j.Offer.Tag)) {
		return s, fmt.Errorf("daemon identity, mode or installed version changed")
	}
	return s, nil
}

func (c *daemonCoordinator) service(ctx context.Context, manual bool) (string, error) {
	s, err := c.send(ctx, hostMessage{Action: "poll"})
	if err != nil {
		return "", err
	}
	j := c.j
	if s.Phase == "switching" {
		if j.Transaction == "" || s.Transaction != j.Transaction || !c.matches(s) {
			return "", fmt.Errorf("unrecognized maintenance claim; recovery required")
		}
		return c.finish(ctx, s)
	}
	if j.Transaction != "" {
		if j.Claimed && s.Transaction == j.Transaction && s.Phase != "idle" {
			return "", fmt.Errorf("cannot replay a previously claimed transaction")
		}
		// A lost result reply or an unsuccessful claim. Never replay a switch.
		j.Transaction = ""
		j.Claimed, j.RestartAttempted = false, false
		if err := j.save(); err != nil {
			return "", err
		}
	}
	var offer *harnesses.Offer
	if s.Phase == "idle" {
		// A paired check bypasses both timers but only the local CLI can
		// select "apply". Older guests omit checkState.
		forceCheck := manual || s.CheckState == "queued"
		if !forceCheck && c.now.Before(j.RetryAfter) {
			return "Release check failed; waiting to retry host GitHub access", nil
		}
		age := c.now.Sub(j.Checked)
		if !forceCheck && j.RetryAfter.IsZero() && !j.Checked.IsZero() && age >= 0 && age < 30*time.Minute && s.CheckedAt > 0 && s.CheckedAt == j.PublishedAt && (s.OfferedTag == "" && j.Offer == nil || c.matches(s)) {
			return "No pending request", nil
		}
		offer, err = c.resolve(ctx, "")
		if err != nil {
			_, report := c.send(ctx, hostMessage{Action: "check-failed"})
			if !errors.Is(report, errConflict) {
				j.RetryAfter = c.now.Add(15 * time.Minute)
				j.Offer = nil
			}
			return "", errors.Join(err, report, j.save())
		}
		msg := hostMessage{Action: "publish"}
		if offer != nil {
			msg.Feed = offer.Feed
			if manual {
				msg.Action = "apply"
			}
		}
		// A paired request may race the network lookup. Preserve the
		// previous frozen selection if publication conflicts.
		s, err = c.send(ctx, msg)
		if err != nil {
			return "", err
		}
		j.RetryAfter = time.Time{}
		j.Offer = nil
		if offer != nil {
			j.Offer = &offer.Release
		}
		j.PublishedAt = s.CheckedAt
		j.Checked = c.now
		if err := j.save(); err != nil {
			return "", err
		}
		if s.Phase == "idle" {
			if offer == nil {
				return "current", nil
			}
			if manual || !c.matches(s) {
				return "", fmt.Errorf("daemon did not accept the verified offer")
			}
			return "Published " + offer.Release.Tag, nil
		}
	}
	if s.Phase != "pending" && s.Phase != "deferred" || !transactionID.MatchString(s.Transaction) || !requestID.MatchString(s.RequestID) {
		return "", fmt.Errorf("unexpected daemon request")
	}
	if !c.matches(s) || s.Automatic && (s.Forced || !s.AutoUpdateWhenIdle || s.RequestID != s.Transaction) ||
		s.CheckedAt <= 0 || s.CheckedAt != j.PublishedAt || j.Checked.IsZero() || c.now.Before(j.Checked) || c.now.Sub(j.Checked) > 24*time.Hour {
		return "", c.reject(ctx, s, "selection", fmt.Errorf("stale or unauthorized daemon request"))
	}
	// A bulk confirmation covers only the displayed release. A different
	// valid paired request keeps its frozen offer and can resume independently.
	if c.expected != nil && *j.Offer != *c.expected {
		return "", fmt.Errorf("%w: pending release %s differs from confirmed bulk plan %s", errConflict, j.Offer.Tag, c.expected.Tag)
	}
	// Do not re-upload a staged archive every minute to a busy VM.
	if s.Forced {
		// Only the paired guest can escalate. Acknowledging pickup never
		// grants maintenance: staging still ends in a single confirmed claim.
		j.DeferredTransaction, j.DeferredUntil = "", time.Time{}
		j.Status = "Checking forced update " + s.OfferedTag
		if err := j.save(); err != nil {
			return "", err
		}
		next, err := c.send(ctx, hostMessage{Action: "staging", Transaction: s.Transaction, Tag: s.OfferedTag})
		if err != nil {
			return "", err
		}
		if !next.Forced || next.Transaction != s.Transaction || next.RequestID != s.RequestID ||
			next.Phase != "pending" || !c.matches(next) {
			return "", fmt.Errorf("forced update changed before staging")
		}
	} else if !manual && s.Phase == "deferred" && j.DeferredTransaction == s.Transaction && c.now.Before(j.DeferredUntil) {
		return "Deferred until idle", nil
	}
	if offer == nil {
		// Only the host's last published selection may select an exact asset.
		offer, err = c.resolve(ctx, j.Offer.Tag)
		if err != nil {
			return "", c.reject(ctx, s, "lookup", err)
		}
	}
	if offer == nil || offer.Release != *j.Offer {
		return "", c.reject(ctx, s, "changed", fmt.Errorf("frozen release metadata changed"))
	}
	j.Status = "Staging " + offer.Release.Tag
	if err := j.save(); err != nil {
		return "", err
	}
	var attempted, claimed bool
	err = c.deploy(ctx, offer, func(ctx context.Context, rel state.HarnessRelease) error {
		if attempted || rel != offer.Release {
			return fmt.Errorf("unexpected staged release")
		}
		j.Transaction = s.Transaction
		if err := j.save(); err != nil {
			return err
		}
		attempted = true
		reply, err := c.send(ctx, hostMessage{Action: "claim", Tag: rel.Tag, Transaction: s.Transaction})
		if err != nil {
			return err
		}
		if reply.Phase != "switching" || reply.Transaction != s.Transaction || reply.InstalledTag != s.InstalledTag || !c.matches(reply) {
			return fmt.Errorf("unconfirmed daemon maintenance claim")
		}
		claimed = true
		j.Claimed = true
		j.Status = "Verifying restart of " + offer.Release.Tag
		return j.save()
	})
	if !attempted {
		if err == nil {
			err = fmt.Errorf("deployment did not request maintenance")
		}
		return "", c.reject(ctx, s, "stage", err)
	}
	if !claimed {
		if errors.Is(err, errConflict) {
			next, pollErr := c.send(ctx, hostMessage{Action: "poll"})
			if pollErr == nil && !next.Forced && next.Phase == "deferred" && next.Transaction == s.Transaction {
				j.Transaction = ""
				j.DeferredTransaction = s.Transaction
				j.DeferredUntil = c.now.Add(5 * time.Minute)
				return "Deferred until idle", j.save()
			}
		}
		return "", err
	}
	// A verified rollback leaves the original receipt in place.
	status, report := c.finish(ctx, s)
	return status, errors.Join(err, report)
}

func (c *daemonCoordinator) matches(s daemonStatus) bool {
	o := c.j.Offer
	return o != nil && s.OfferedTag == o.Tag && s.SHA256 == o.SHA256 && semver.Canonical(o.Tag) == o.Tag && semver.Prerelease(o.Tag) == ""
}

func (c *daemonCoordinator) reject(ctx context.Context, s daemonStatus, failure string, cause error) error {
	c.j.Checked = time.Time{}
	if semver.Canonical(s.OfferedTag) != s.OfferedTag || s.OfferedTag == "" || len(s.OfferedTag) >= 160 {
		return cause
	}
	if !s.Forced {
		failure = "" // Older guests reject unknown fields.
	}
	_, err := c.send(ctx, hostMessage{Action: "result", Transaction: s.Transaction, Tag: s.OfferedTag, Result: "failed", Failure: failure})
	return errors.Join(cause, err)
}

func (c *daemonCoordinator) finish(ctx context.Context, s daemonStatus) (string, error) {
	result, verifyErr := c.verify(ctx, s)
	if verifyErr != nil {
		result = "recovery-required"
	}
	_, err := c.send(ctx, hostMessage{Action: "result", Transaction: s.Transaction, Tag: s.OfferedTag, Result: result})
	if err != nil || verifyErr != nil {
		return result, errors.Join(err, verifyErr)
	}
	c.j.Transaction = ""
	c.j.Claimed, c.j.RestartAttempted = false, false
	if result == "ready" {
		c.j.Offer = nil
	}
	return result, c.j.save()
}
