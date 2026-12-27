package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/tailnet"
)

func launchTailnet(ctx context.Context, m *harnesses.Manifest) int {
	if err := runTailnet(ctx, m); err != nil && ctx.Err() == nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	return cli.ExitOK
}

func runTailnet(ctx context.Context, m *harnesses.Manifest) error {
	if err := app.ValidateTailnet(env.StateRoot, m); err != nil {
		return err
	}
	id := m.Tailnet.SandboxID()
	dir := filepath.Join(env.StateRoot, "tailnet")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	release, err := state.TryAcquireFileLock(filepath.Join(dir, id+".lock"))
	if err != nil {
		return err
	}
	if release == nil {
		return fmt.Errorf("another tailnet invocation owns %s", id)
	}
	defer release()
	auth := os.Getenv("ASB_TAILNET_AUTH_FILE")
	if auth == "" {
		auth = filepath.Join(dir, m.Name+".auth")
	}
	flow := &app.RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: env.Console}
	plan, err := flow.PlanTailnet(ctx, m, auth)
	if err != nil {
		return err
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		return err
	}
	bundle, err := tailnet.Bundle(dir, app.GuestArch())
	if err != nil {
		return err
	}
	defer os.Remove(bundle)
	env.Console.Info("Checking the authenticated AO secondary for %s", id)
	t := plan.Target
	return tailnet.WithTarget(ctx, t, func(ctx context.Context, port int, hostID string) error {
		if plan.Create {
			binding := state.TailnetBinding{Harness: m.Name, Hostname: t.Hostname, HostID: hostID}
			req := contract.CreateCommand{ID: id, Profile: t.Profile, Agent: "tailnet", Resources: contract.Resources{CPUs: 2, Memory: "3G"}}
			if createSandbox(ctx, req, &binding) != cli.ExitOK {
				return fmt.Errorf("could not provision publisher %s", id)
			}
		}
		var client *guest.Client
		err := env.Console.Task("Preparing tailnet publisher "+id, func(*cli.TaskHandle) error {
			var err error
			client, err = flow.LoadTailnet(ctx, m, hostID, auth, bundle)
			return err
		})
		if err != nil {
			return err
		}
		defer client.Close()
		env.Console.Info("Waiting for the Tailscale relay, HTTPS certificate and AO connection")
		return tailnet.Run(ctx, client, port, hostID, t.Hostname, func(url string) {
			fmt.Fprintf(os.Stdout, "\nAO Android address  %s\nUse the daemon’s remote-host pairing code on first connection.\nCtrl+C closes forwarding. Reopen with asb harness %s\n", url, m.Name)
		})
	})
}
