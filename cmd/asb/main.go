// asb — agent sandbox CLI (cobra + fang front-end; §17 command tree).
package main

import (
	"context"
	"errors"
	"io"
	"os"

	"asb/internal/app"
	"asb/internal/cli"

	"github.com/charmbracelet/fang"
)

func main() {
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
	// §02: close the per-invocation file log with the final exit code.
	if theInvLog != nil {
		app.SetInvLog(nil)
		theInvLog.Close(code)
	}
	os.Exit(code)
}
