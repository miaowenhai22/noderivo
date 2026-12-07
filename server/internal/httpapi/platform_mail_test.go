package httpapi

import (
	"bytes"
	"encoding/json"
	"github.com/miaonex/noderivo/server/internal/store"
	"strings"
	"testing"
)

func TestPlatformMailSecrets(t *testing.T) {
	a := &API{mailKey: bytes.Repeat([]byte{31}, 32)}
	in := mailInput{Host: "smtp.example.test", Port: 80, User: "smtp-credential-id", From: "sender@example.test", Password: "private-test-secret"}
	r, err := a.makeDraft(store.PlatformMail{}, in)
	if err != nil {
		t.Fatal(err)
	}
	if r.Secret == "" || r.Secret == in.Password {
		t.Fatal("password was not encrypted")
	}
	s := store.PlatformMail{Draft: r}
	raw, err := json.Marshal(a.mailView(s))
	if err != nil || strings.Contains(string(raw), r.Secret) || strings.Contains(string(raw), in.Password) {
		t.Fatal("credential disclosure")
	}
	in.Password = ""
	saved, err := a.makeDraft(s, in)
	if err != nil {
		t.Fatal(err)
	}
	mail, err := a.openMail(saved)
	if err != nil || mail.password != "private-test-secret" {
		t.Fatal("password not preserved")
	}
	in.Host = "different.example.test"
	if _, err := a.makeDraft(s, in); err == nil {
		t.Fatal("password reused at different host")
	}
	saved.Host = in.Host
	if _, err := a.openMail(saved); err == nil {
		t.Fatal("ciphertext not bound to route")
	}
	a.mailKey = nil
	if _, err := a.makeDraft(s, in); err == nil {
		t.Fatal("missing deployment key accepted")
	}
}

func TestSMTPModeFromEnvironmentAndDraft(t *testing.T) {
	vars := map[string]string{"NODERIVO_SMTP_ADDR": "relay.example:465", "NODERIVO_MAIL_FROM": "sender@example.test", "NODERIVO_SMTP_IMPLICIT_TLS": "true"}
	env := func(key string) string { return vars[key] }
	a := &API{consoleOrigin: "https://console.example.test", mailKey: bytes.Repeat([]byte{9}, 32)}
	if err := a.ConfigurePublicAccounts(env); err != nil {
		t.Fatal(err)
	}
	if !a.publicMail.implicitTLS || !a.environmentRoute().ImplicitTLS {
		t.Fatal("environment mode lost")
	}
	in := mailInput{Host: "relay.example", Port: 465, ImplicitTLS: true, From: "sender@example.test"}
	draft, err := a.makeDraft(store.PlatformMail{}, in)
	if err != nil {
		t.Fatal(err)
	}
	mail, err := a.openMail(draft)
	if err != nil || !mail.implicitTLS {
		t.Fatal("draft mode lost", err)
	}
	delete(vars, "NODERIVO_SMTP_IMPLICIT_TLS")
	if err := a.ConfigurePublicAccounts(env); err != nil || a.publicMail.implicitTLS {
		t.Fatal("missing mode should select STARTTLS", err)
	}
	vars["NODERIVO_SMTP_IMPLICIT_TLS"] = "maybe"
	if err := a.ConfigurePublicAccounts(env); err == nil {
		t.Fatal("accepted invalid mode")
	}
}
