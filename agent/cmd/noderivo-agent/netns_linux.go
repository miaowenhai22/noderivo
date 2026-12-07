//go:build linux

package main

import (
	"errors"
	"net"
	"os"
	"os/user"
	"strconv"

	"github.com/miaonex/noderivo/agent/internal/netnsdial"
)

func runNetNSHelper() error {
	account, err := user.Lookup("noderivo-agent")
	if err != nil {
		return err
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return err
	}
	connection, err := net.FileConn(os.Stdin)
	if err != nil {
		return err
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		_ = connection.Close()
		return errors.New("NetNS helper requires a local Unix socket")
	}
	return netnsdial.ServeAccepted(unixConnection, "/var/run/docker.sock", uint32(uid))
}
