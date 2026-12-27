package create

import (
	"context"
	"fmt"
	"strings"
	"time"

	"asb/internal/guest"
)

// A seedless clone inherits the template's SSH host keys. Create a new
// identity on the clone's root disk, even when reusing a workspace.
// Check the running daemon before allowing provisioning to continue.
const publisherHostKey = `set -eu
umask 077
key=/etc/ssh/asb_publisher_ed25519_key
tmp=$(mktemp -d /etc/ssh/.publisher.XXXXXXXX)
trap 'rm -rf -- "$tmp"' EXIT
ssh-keygen -q -t ed25519 -N '' -C asb-publisher -f "$tmp/key"
chmod 644 "$tmp/key.pub"
mv -f "$tmp/key" "$key"
mv -f "$tmp/key.pub" "$key.pub"
printf 'HostKey %s\n' "$key" > /etc/ssh/sshd_config.d/00-asb-publisher.conf
/usr/sbin/sshd -t
systemctl reload ssh.service
expected=$(awk '{print $2}' "$key.pub")
for attempt in 1 2 3 4 5; do
    active=$(ssh-keyscan -T 2 -t ed25519 127.0.0.1 2>/dev/null | awk '$2=="ssh-ed25519" {print $3}')
    if [ -n "$active" ] && [ "$active" = "$expected" ]; then cat "$key.pub"; exit 0; fi
    sleep 1
done
exit 1`

func provisionPublisherKey(ctx context.Context, c *Context) error {
	result, err := c.Guest.SandboxExec(ctx, guest.RootBashScriptInvocation("publisher-host-key", publisherHostKey), 30*time.Second)
	if err != nil {
		return fmt.Errorf("publisher SSH host key: %w", err)
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("publisher SSH host key activation failed (exit %d)", result.ExitCode)
	}
	pin := strings.TrimSpace(result.Stdout)
	if _, err := guest.PublisherKey(pin); err != nil {
		return err
	}
	c.State.PublisherHostKey = pin
	return nil
}
