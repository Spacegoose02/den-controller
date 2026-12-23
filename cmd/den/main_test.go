package main

import "testing"

func TestSite(t *testing.T) {
	for in, want := range map[string]struct {
		origin, rp string
		bad        bool
	}{
		"":                             {},
		"https://den.example.com":      {origin: "https://den.example.com", rp: "den.example.com"},
		"https://den.example.com:8443": {origin: "https://den.example.com:8443", rp: "den.example.com"},
		"https://192.0.2.10:8420":      {origin: "https://192.0.2.10:8420"}, // passkeys can't use an address
		"den.example.com":              {bad: true},
	} {
		o, rp, err := site(in)
		if o != want.origin || rp != want.rp || (err != nil) != want.bad {
			t.Errorf("site(%q) = %q, %q, %v", in, o, rp, err)
		}
	}
}

func TestWritable(t *testing.T) {
	if err := writable(t.TempDir() + "/new"); err != nil {
		t.Error(err)
	}
	if err := writable("/proc/nothing-here"); err == nil {
		t.Error("a folder that can't be made was accepted")
	}
}
