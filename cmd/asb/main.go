// asb — agent sandbox CLI (cobra + fang front-end).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/qemu"

	"github.com/charmbracelet/fang"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "__qemu-network" {
		if err := qemu.New(os.Args[2]).Relay(os.Args[3]); err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "__oauth-worker" {
		e := &app.Env{StateRoot: os.Args[2], DiskRoot: os.Args[3]}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := app.RunOAuthWorker(ctx, e); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	root := newRoot()
	err := fang.Execute(context.Background(), root,
		fang.WithVersion(cli.Version()),
		fang.WithErrorHandler(func(w io.Writer, styles fang.Styles, err error) {
			var ec *exitCode
			if errors.As(err, &ec) {
				// verbs + gating report failures via the console (stderr)
				// BEFORE returning the code — nothing extra to print.
				return
			}
			// framework errors (unknown command/flag, flag parse) get the
			// styled fang treatment.
			fang.DefaultErrorHandler(w, styles, err)
		}),
	)
	code := mapExit(err)
	// close the per-invocation file log with the final exit code.
	if theInvLog != nil {
		app.SetInvLog(nil)
		theInvLog.Close(code)
	}
	os.Exit(code)
}
