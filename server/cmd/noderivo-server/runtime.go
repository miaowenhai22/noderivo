package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

type options struct {
	roles
	webAddr, gwAddr, ctrlAddr string
	check, version            bool
}

func setting(key, fallback string) string {
	if v := os.Getenv("NODERIVO_" + key); v != "" {
		return v
	}
	return fallback
}

func optionsFor(args []string) (options, error) {
	var o options
	f := flag.NewFlagSet("noderivo-server", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	defaults, ok := os.LookupEnv("NODERIVO_ROLES")
	if !ok {
		defaults = "controller"
	}
	names := f.String("roles", defaults, "web,controller,gateway")
	f.BoolVar(&o.check, "healthcheck", false, "check enabled local services")
	f.BoolVar(&o.version, "version", false, "show version")
	if err := f.Parse(args); err != nil || f.NArg() != 0 {
		return o, errors.New("invalid command line")
	}
	if o.version {
		return o, nil
	}
	var err error
	o.roles, err = parseRoles(*names)
	if err != nil {
		return o, err
	}
	o.webAddr = setting("WEB_LISTEN", ":8088")
	o.ctrlAddr = setting("LISTEN_ADDR", ":8080")
	o.gwAddr = setting("GATEWAY_LISTEN", ":8090")
	if o.web {
		o.ctrlAddr = setting("LISTEN_ADDR", "127.0.0.1:8080")
		o.gwAddr = setting("GATEWAY_LISTEN", "127.0.0.1:8090")
	}
	return o, nil
}

func (o options) addresses() []string {
	var out []string
	if o.gateway {
		out = append(out, o.gwAddr)
	}
	if o.web {
		out = append(out, o.webAddr)
	}
	if o.controller {
		out = append(out, o.ctrlAddr)
	}
	return out
}

func localAddress(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || port == "0" {
		return "", errors.New("invalid service address")
	}
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if host == "::" {
		host = "::1"
	}
	return net.JoinHostPort(host, port), nil
}

func (o options) health() error {
	client := http.Client{Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, addr := range o.addresses() {
		host, err := localAddress(addr)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+host+"/healthz", nil)
		if err != nil {
			return err
		}
		if o.web && addr == o.webAddr {
			req.Host = consoleHost()
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("unhealthy service %s", addr)
		}
	}
	return nil
}

func newHTTP(addr string, h http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
}

func closeAll(ls []net.Listener) {
	for _, l := range ls {
		l.Close()
	}
}
func bindAll(addrs []string) ([]net.Listener, error) {
	var ls []net.Listener
	for _, addr := range addrs {
		if strings.HasSuffix(addr, ":0") {
			closeAll(ls)
			return nil, errors.New("fixed port required")
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			closeAll(ls)
			return nil, err
		}
		ls = append(ls, l)
	}
	return ls, nil
}

func serveAll(ctx context.Context, services []*http.Server, ls []net.Listener) error {
	if len(services) == 0 || len(services) != len(ls) {
		return errors.New("invalid listener set")
	}
	failures := make(chan error, len(services))
	for i, s := range services {
		go func() { failures <- s.Serve(ls[i]) }()
	}
	var result error
	select {
	case result = <-failures:
	case <-ctx.Done():
	}
	deadline, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	stopped := make(chan error, len(services))
	for _, s := range services {
		go func() {
			err := s.Shutdown(deadline)
			if err != nil {
				s.Close()
			}
			stopped <- err
		}()
	}
	for range services {
		result = errors.Join(result, <-stopped)
	}
	return result
}
