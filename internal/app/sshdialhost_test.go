package app

import (
	"context"
	"errors"
	"testing"

	"asb/internal/virt"
)

// dialFake overrides the two provider facts the ssh dial-host resolver
// reads (the batched snapshot and the live IP query); every other method
// rides the failingProvider stand-in. Pointer receivers so the spawn
// counters survive the interface copy.
type dialFake struct {
	failingProvider
	snapIP    string
	snapErr   error
	ip        string
	ipErr     error
	snapCalls int
	ipCalls   int
}

func (f *dialFake) SnapshotVMs(context.Context, []string) (map[string]virt.VMInfo, error) {
	f.snapCalls++
	if f.snapErr != nil {
		return nil, f.snapErr
	}
	return map[string]virt.VMInfo{"sbx": {Found: true, State: virt.StateRunning, IP: f.snapIP}}, nil
}

func (f *dialFake) GetVMIP(context.Context, string) (string, error) {
	f.ipCalls++
	if f.ipErr != nil {
		return "", f.ipErr
	}
	return f.ip, nil
}

func TestSnapshotFromFactsReusesWorkerIPs(t *testing.T) {
	fake := &dialFake{ipErr: errors.New("unexpected live IP query")}
	facts := map[string]virt.VMInfo{
		"gateway": {Found: true, State: virt.StateRunning, IP: "192.0.2.5"},
		"sandbox": {Found: true, State: virt.StateRunning, IP: "192.0.2.6"},
	}
	snap := snapshotFromFacts(fake, facts)
	resolve := snap.ResolveIP()
	for i := 0; i < 4; i++ {
		for name, fact := range facts {
			if ip, err := resolve(name); err != nil || ip != fact.IP {
				t.Fatalf("cached %s IP=%q err=%v", name, ip, err)
			}
		}
	}
	if fake.snapCalls != 0 || fake.ipCalls != 0 {
		t.Fatalf("reused facts trigger provider queries: snapshots=%d IPs=%d", fake.snapCalls, fake.ipCalls)
	}
	snap.Invalidate("sandbox")
	if _, err := resolve("sandbox"); err == nil || fake.ipCalls != 1 {
		t.Fatal("invalidation does not restore live IP resolution")
	}
}

// sshDialHost is IP-first: a provider-reported mgmt IP wins verbatim; a
// resolution miss (failed query, or a VM found with no adapter IP) renders
// the caller's name fallback instead of failing - the block/one-liner must
// never turn a dead KVP daemon into a failed verb.
func TestSSHDialHostIPFirst(t *testing.T) {
	fake := &dialFake{snapIP: "192.0.2.5", ip: "192.0.2.5"}
	resolved := NewVMSnapshot(context.Background(), fake, "sbx")
	if got := sshDialHost(resolved, "sbx", "sbx.mshome.net"); got != "192.0.2.5" {
		t.Errorf("resolved dial host = %q, want the mgmt IP", got)
	}
	// Spawn budget: ONE batched snapshot spawn; the IP rides the snapshot
	// cache (no second spawn for the IP query).
	if fake.snapCalls != 1 || fake.ipCalls != 0 {
		t.Errorf("resolved spawn budget: SnapshotVMs=%d (want 1), GetVMIP=%d (want 0)", fake.snapCalls, fake.ipCalls)
	}

	miss := NewVMSnapshot(context.Background(), &dialFake{snapErr: errors.New("kvp dead"), ipErr: errors.New("kvp dead")}, "sbx")
	if got := sshDialHost(miss, "sbx", "sbx.mshome.net"); got != "sbx.mshome.net" {
		t.Errorf("unresolved dial host = %q, want the name fallback", got)
	}

	// found VM, empty adapter IP (booting/KVP-lagging): fallback too — and
	// the empty-IP verdict on a RUNNING vm must NOT have been negative-
	// cached from the batch snapshot: the IP() miss re-queries live (the
	// start-then-dial contract; IPChecked semantics untouched).
	emptyFake := &dialFake{snapIP: ""}
	empty := NewVMSnapshot(context.Background(), emptyFake, "sbx")
	if got := sshDialHost(empty, "sbx", "sbx.mshome.net"); got != "sbx.mshome.net" {
		t.Errorf("empty-IP dial host = %q, want the name fallback", got)
	}
	if emptyFake.ipCalls != 1 {
		t.Errorf("empty-IP spawn budget: GetVMIP=%d (want 1 — a running VM's empty IP stays live-query-able)", emptyFake.ipCalls)
	}
}
