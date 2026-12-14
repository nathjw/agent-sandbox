package software

import "testing"

func TestSpec(t *testing.T) {
	for cli, pkg := range packages {
		spec := Spec{Executable: cli, Package: pkg, Desired: "latest", Tested: "0.2.2-rc.5", Probe: "--version", Update: "npm-stage", Health: "--help"}
		if err := spec.Validate(cli); err != nil {
			t.Fatal(err)
		}
		for _, mutate := range []func(*Spec){
			func(s *Spec) { s.Desired = "unstable" },
			func(s *Spec) { s.Tested = "1.2" },
			func(s *Spec) { s.Package = "@other/tool" },
			func(s *Spec) { s.Health = "install" },
			func(s *Spec) { s.Probe = "" },
			func(s *Spec) { s.Update = "npm install" },
		} {
			s := spec
			mutate(&s)
			if s.Validate(cli) == nil {
				t.Fatal(s)
			}
		}
	}
}
