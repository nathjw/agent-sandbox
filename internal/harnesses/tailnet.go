package harnesses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"

	"asb/internal/aobridge"
	"asb/internal/cli"
)

// Tailnet selects one authenticated AO secondary. With SSH the port is on
// the remote host. Without it the port is on the ASB host's IPv4 loopback.
type Tailnet struct {
	Profile  string `json:"profile"`
	Hostname string `json:"hostname"`
	Port     int    `json:"port"`
	SSH      string `json:"ssh,omitempty"`
	HostID   string `json:"hostId,omitempty"`
}

var machineLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var sshAlias = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,252}$`)

func (t Tailnet) SandboxID() string { return "ao-" + t.Hostname }

// The config selects data only. Commands, paths and the executable are
// fixed by ASB, including the key location on both sides of SSH.
func (m *Manifest) configureTailnet(raw []byte, name string) error {
	var doc struct {
		Tailnet *Tailnet `json:"tailnet"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&doc) != nil || doc.Tailnet == nil {
		return fmt.Errorf("tailnet requires a single target without extra fields or service overrides")
	}
	t := doc.Tailnet
	if err := cli.ValidateConfigName("profile", t.Profile); err != nil {
		return err
	}
	if !machineLabel.MatchString(name) || name == "orchestrator" || !machineLabel.MatchString(t.Hostname) {
		return fmt.Errorf("tailnet requires a dedicated harness name and a lowercase DNS label as hostname")
	}
	if t.Port < 1 || t.Port > 65535 || t.SSH != "" && !sshAlias.MatchString(t.SSH) || t.HostID != "" && !aobridge.ValidID(t.HostID) {
		return fmt.Errorf("tailnet requires a secondary port in 1..65535 and accepts an SSH alias and AO hostId")
	}
	home := "/data/.config/harness/" + name
	*m = Manifest{
		Name: name, Tailnet: t, Port: 13881, Home: home, URL: "http://127.0.0.1:13881/livez",
		Serve:  "exec env TS_FORCE_NOISE_443=true " + home + "/current/resources/bin/publisher serve --health 127.0.0.1:{port} --mode ao --https --hostname " + t.Hostname + " --key-file /dev/shm/asb-ao/input.auth --state-dir /data/.asb-ao/node",
		Health: "curl --noproxy '*' -fsS http://127.0.0.1:{port}/livez",
		Bundle: &BundleSpec{Root: home, Executable: "resources/bin/publisher", Verify: "{release}/resources/bin/publisher version"},
	}
	return nil
}
