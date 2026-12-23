package main

import "testing"

func TestRoleSets(t *testing.T) {
	for s, want := range map[string]roles{
		"web": {web: true}, "controller": {controller: true}, "gateway": {gateway: true},
		"web,controller":          {web: true, controller: true},
		"gateway,web":             {web: true, gateway: true},
		"controller,gateway":      {controller: true, gateway: true},
		"web, controller,gateway": {true, true, true},
	} {
		if got, err := parseRoles(s); err != nil || got != want {
			t.Errorf("%q: %v, %v", s, got, err)
		}
	}
	for _, s := range []string{"", "web,", "DB", "web,web", "gateway,,controller"} {
		if _, err := parseRoles(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}
