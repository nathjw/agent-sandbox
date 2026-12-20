package virt

import (
	"context"
	"fmt"
	"net"
	"strconv"
)

// SSHAddress preserves the management IP contract for inventory. Providers
// using port forwarding expose the forwarded port separately from the IP.
func SSHAddress(p Provider, name, ip string) (string, error) {
	if f, ok := p.(interface{ SSHPort(string) (int, error) }); ok && ip != "" {
		port, err := f.SSHPort(name)
		if err != nil {
			return "", err
		}
		if port < 1 || port > 65535 {
			return "", fmt.Errorf("invalid management port for %s", name)
		}
		return net.JoinHostPort(ip, strconv.Itoa(port)), nil
	}
	return ip, nil
}

func ResolveSSH(ctx context.Context, p Provider, name string) (string, error) {
	ip, err := p.GetVMIP(ctx, name)
	if err != nil {
		return "", err
	}
	return SSHAddress(p, name, ip)
}
