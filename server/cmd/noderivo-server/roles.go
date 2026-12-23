package main

import (
	"errors"
	"strings"
)

type roles struct {
	web, controller, gateway bool
}

// Unconfigured installations retain their controller-only behavior.
func parseRoles(value string) (roles, error) {
	var r roles
	for _, name := range strings.Split(value, ",") {
		var enabled *bool
		switch strings.TrimSpace(name) {
		case "web":
			enabled = &r.web
		case "controller":
			enabled = &r.controller
		case "gateway":
			enabled = &r.gateway
		default:
			return roles{}, errors.New("roles must be a comma-separated subset of web,controller,gateway")
		}
		if *enabled {
			return roles{}, errors.New("duplicate role")
		}
		*enabled = true
	}
	return r, nil
}
