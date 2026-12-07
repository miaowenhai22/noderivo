package httpapi

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Exercise the real SMTP sender against a private CA in a separate process,
// so installing that test CA cannot affect other TLS clients in the suite.
func TestSMTPEncryptionModes(t *testing.T) {
	if os.Getenv("NODERIVO_TLS_TEST_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSMTPEncryptionModes$")
		cmd.Env = append(os.Environ(), "NODERIVO_TLS_TEST_CHILD=1", "GODEBUG=x509usefallbackroots=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return
	}
	certs := httptest.NewTLSServer(nil)
	certs.Close()
	roots := x509.NewCertPool()
	roots.AddCert(certs.Certificate())
	x509.SetFallbackRoots(roots)
	for _, tc := range []struct {
		name              string
		implicit, badHost bool
	}{{"implicit", true, false}, {"upgrade", false, false}, {"wrong certificate", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			done := make(chan error, 1)
			go func() { done <- receiveTLSMail(l, certs.TLS, tc.implicit) }()
			m := accountMail{addr: l.Addr().String(), host: "127.0.0.1", implicitTLS: tc.implicit, user: "user", password: "test", from: "test@example.invalid"}
			if tc.badHost {
				m.host = "wrong.invalid"
			}
			err = m.send(context.Background(), "test@example.invalid", "test", "")
			peerErr := <-done
			if tc.badHost {
				if err == nil || peerErr == nil {
					t.Fatal("accepted unverified connection")
				}
				return
			}
			if err != nil || peerErr != nil {
				t.Fatalf("send=%v receive=%v", err, peerErr)
			}
		})
	}
}

func receiveTLSMail(l net.Listener, config *tls.Config, implicit bool) error {
	conn, err := l.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	secure := false
	upgrade := func() error {
		socket := tls.Server(conn, config)
		if err := socket.Handshake(); err != nil {
			return err
		}
		conn = socket
		secure = true
		return nil
	}
	if implicit {
		if err := upgrade(); err != nil {
			return err
		}
	}
	fmt.Fprint(conn, "220 localhost test\r\n")
	reader := textproto.NewReader(bufio.NewReader(conn))
	for {
		line, err := reader.ReadLine()
		if err != nil {
			return err
		}
		verb, _, _ := strings.Cut(line, " ")
		switch verb {
		case "EHLO":
			if secure {
				method := "PLAIN"
				if implicit {
					method = "LOGIN"
				}
				fmt.Fprintf(conn, "250-test\r\n250 AUTH %s\r\n", method)
			} else {
				fmt.Fprint(conn, "250-test\r\n250 STARTTLS\r\n")
			}
		case "STARTTLS":
			if secure {
				return fmt.Errorf("duplicate TLS negotiation")
			}
			fmt.Fprint(conn, "220 begin TLS\r\n")
			if err := upgrade(); err != nil {
				return err
			}
			reader = textproto.NewReader(bufio.NewReader(conn))
		case "AUTH":
			if !secure {
				return fmt.Errorf("authentication before TLS")
			}
			if implicit {
				if strings.TrimSpace(line) != "AUTH LOGIN" {
					return fmt.Errorf("expected LOGIN")
				}
				for _, item := range []struct{ prompt, want string }{{"Username:", "user"}, {"Password:", "test"}} {
					fmt.Fprintf(conn, "334 %s\r\n", base64.StdEncoding.EncodeToString([]byte(item.prompt)))
					reply, err := reader.ReadLine()
					if err != nil || reply != base64.StdEncoding.EncodeToString([]byte(item.want)) {
						return fmt.Errorf("invalid LOGIN response")
					}
				}
			}
			fmt.Fprint(conn, "235 ok\r\n")
		case "MAIL", "RCPT":
			fmt.Fprint(conn, "250 ok\r\n")
		case "DATA":
			fmt.Fprint(conn, "354 continue\r\n")
			if _, err := reader.ReadDotBytes(); err != nil {
				return err
			}
			_, err = fmt.Fprint(conn, "250 accepted\r\n")
			return err
		default:
			return fmt.Errorf("unexpected SMTP command %s", verb)
		}
	}
}
