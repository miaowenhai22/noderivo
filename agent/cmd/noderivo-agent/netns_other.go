//go:build !linux

package main

import "errors"

func runNetNSHelper() error { return errors.New("NetNS helper requires Linux") }
