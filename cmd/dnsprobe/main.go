// Debug probe: print the exact readiness script body the CLI pushes (with
// the DNS-gate checks) for hand-execution against a live gateway.
//
//	go run ./cmd/dnsprobe readiness <gatewayIP> > script.sh
package main

import (
	"fmt"
	"os"

	"asb/internal/gateway"
)

func main() {
	if len(os.Args) < 3 || os.Args[1] != "readiness" {
		fmt.Fprintln(os.Stderr, "usage: dnsprobe readiness <gatewayIP>")
		os.Exit(2)
	}
	fmt.Print(gateway.ReadinessScript(os.Args[2]))
}
