package main

import (
	"context"
	"errors"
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
	t := *m.Tailnet
	id := t.SandboxID()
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
	store := state.NewStore(env.SandboxDir(id))
	create := !store.Exists()
	if create {
		if err := tailnet.CheckInput(auth); err != nil {
			return err
		}
	} else {
		st, err := store.Load()
		if err != nil {
			return err
		}
		if t.HostID == "" && st.Config.Tailnet != nil {
			t.HostID = st.Config.Tailnet.HostID
		}
		if err := app.CheckTailnetBinding(st, m, t.HostID); err != nil {
			return err
		}
		svc := env.VMRuntime()
		sb, err := svc.VMExists(ctx, st.VMS.Sandbox.Name)
		if err != nil {
			return err
		}
		gw, err := svc.VMExists(ctx, st.VMS.Gateway.Name)
		if err != nil {
			return err
		}
		if sb != gw {
			return errors.New("publisher VM pair is incomplete, inspect it before recreating")
		}
		create = !sb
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
	return tailnet.WithTarget(ctx, t, func(ctx context.Context, port int, hostID string) error {
		if create {
			binding := state.TailnetBinding{Harness: m.Name, Hostname: t.Hostname, HostID: hostID}
			req := contract.CreateCommand{ID: id, Profile: t.Profile, Agent: "tailnet", Resources: contract.Resources{CPUs: 2, Memory: "3G"}}
			if createSandbox(ctx, req, &binding) != cli.ExitOK {
				return fmt.Errorf("could not provision publisher %s", id)
			}
		}
		flow := &app.RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: env.Console}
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
