package main

import "testing"

func TestPairArgsEitherOrder(t *testing.T) {
	for _, args := range [][]string{{"-name", "laptop", "CODE"}, {"CODE", "-name", "laptop"}, {"CODE", "-name=laptop"}} {
		code, name, err := pairArgs(args)
		if err != nil || code != "CODE" || name != "laptop" {
			t.Errorf("%v: %q %q %v", args, code, name, err)
		}
	}
	if code, name, err := pairArgs([]string{"CODE"}); err != nil || code != "CODE" || name != "" {
		t.Errorf("code only: %q %q %v", code, name, err)
	}
	for _, bad := range [][]string{{}, {"A", "B"}, {"-name", "x"}} {
		if _, _, err := pairArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if p := portOfURL("https://[fd00::1]"); p != "443" {
		t.Errorf("IPv6 without port: %s", p)
	}
	if p := portOfURL("https://[fd00::1]:47475"); p != "47475" {
		t.Errorf("IPv6 with port: %s", p)
	}
}
