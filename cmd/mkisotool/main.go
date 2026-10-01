// mkisotool writes a cloud-init NoCloud cidata ISO (volume label "cidata") —
// the PoC P1 / §vm-factory 3a seed ISO writer. Not part of the asb CLI.
//
// Usage: mkisotool [-rr] -o <out.iso> <name>=<path> [<name>=<path>...]
//
//	-rr=false  write plain 8.3 names for diagnostics; NoCloud needs Rock Ridge.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"asb/internal/iso9660"
)

func main() {
	rr := flag.Bool("rr", true, "preserve NoCloud filenames with Rock Ridge (disable only for diagnostics)")
	out := flag.String("o", "", "output ISO path")
	flag.Parse()
	if *out == "" || flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: mkisotool [-rr] -o <out.iso> <name>=<path> [...]")
		os.Exit(2)
	}
	files := make([]iso9660.File, 0, flag.NArg())
	for _, a := range flag.Args() {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" || v == "" {
			fmt.Fprintf(os.Stderr, "bad file spec %q (want name=path)\n", a)
			os.Exit(2)
		}
		files = append(files, iso9660.File{Name: k, Path: v})
	}
	f, err := os.Create(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	if err := iso9660.Build(files, iso9660.Options{RockRidge: *rr, Label: "cidata"}, f); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
