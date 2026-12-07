package httpapi

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestPasskeyRegistrationAndStepUpRequireUserVerification(t *testing.T) {
	const origin = "https://nd.example.test"
	const rpID = "nd.example.test"
	wa, err := webauthn.New(&webauthn.Config{RPID: rpID, RPDisplayName: "Noderivo", RPOrigins: []string{origin}})
	if err != nil {
		t.Fatal(err)
	}
	user := passkeyUser{user: domain.User{ID: "11111111-1111-1111-1111-111111111111", Username: "alice"}}
	_, session, err := wa.BeginRegistration(user, webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired}))
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credentialID := []byte("test-passkey-credential")
	pad := func(value []byte) []byte { out := make([]byte, 32); copy(out[32-len(value):], value); return out }
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: pad(key.X.Bytes()), -3: pad(key.Y.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	rpHash := sha256.Sum256([]byte(rpID))
	registrationData := append([]byte{}, rpHash[:]...)
	registrationData = append(registrationData, 0x45, 0, 0, 0, 0) // UP + UV + attested credential.
	registrationData = append(registrationData, make([]byte, 16)...)
	length := make([]byte, 2)
	binary.BigEndian.PutUint16(length, uint16(len(credentialID)))
	registrationData = append(registrationData, length...)
	registrationData = append(registrationData, credentialID...)
	registrationData = append(registrationData, cose...)
	attestation, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": registrationData})
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	clientData := func(kind, challenge string) []byte {
		data, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": origin, "crossOrigin": false})
		return data
	}
	registrationBody, err := json.Marshal(map[string]any{"id": encode(credentialID), "rawId": encode(credentialID), "type": "public-key", "response": map[string]any{"clientDataJSON": encode(clientData("webauthn.create", session.Challenge)), "attestationObject": encode(attestation)}})
	if err != nil {
		t.Fatal(err)
	}
	registrationRequest := httptest.NewRequest("POST", origin+"/register", bytes.NewReader(registrationBody))
	registrationRequest.Header.Set("Content-Type", "application/json")
	credential, err := wa.FinishRegistration(user, *session, registrationRequest)
	if err != nil {
		t.Fatalf("valid UV registration: %v", err)
	}
	if !credential.Flags.UserVerified {
		t.Fatal("registration lost User Verification")
	}
	_, noUVSession, err := wa.BeginRegistration(user, webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired}))
	if err != nil {
		t.Fatal(err)
	}
	registrationData[32] = 0x41 // UP + attested credential; no UV.
	noUVAttestation, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": registrationData})
	if err != nil {
		t.Fatal(err)
	}
	noUVBody, err := json.Marshal(map[string]any{"id": encode(credentialID), "rawId": encode(credentialID), "type": "public-key", "response": map[string]any{"clientDataJSON": encode(clientData("webauthn.create", noUVSession.Challenge)), "attestationObject": encode(noUVAttestation)}})
	if err != nil {
		t.Fatal(err)
	}
	noUVRequest := httptest.NewRequest("POST", origin+"/register", bytes.NewReader(noUVBody))
	noUVRequest.Header.Set("Content-Type", "application/json")
	if _, err := wa.FinishRegistration(user, *noUVSession, noUVRequest); err == nil {
		t.Fatal("registration without User Verification accepted")
	}
	user.credentials = []webauthn.Credential{*credential}
	_, loginSession, err := wa.BeginLogin(user, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		t.Fatal(err)
	}
	assertionData := append([]byte{}, rpHash[:]...)
	assertionData = append(assertionData, 0x05, 0, 0, 0, 1) // UP + UV; counter 1.
	assertionClient := clientData("webauthn.get", loginSession.Challenge)
	clientHash := sha256.Sum256(assertionClient)
	signed := append(append([]byte{}, assertionData...), clientHash[:]...)
	signedHash := sha256.Sum256(signed)
	signature, err := ecdsa.SignASN1(rand.Reader, key, signedHash[:])
	if err != nil {
		t.Fatal(err)
	}
	assertionBody, err := json.Marshal(map[string]any{"id": encode(credentialID), "rawId": encode(credentialID), "type": "public-key", "response": map[string]any{"authenticatorData": encode(assertionData), "clientDataJSON": encode(assertionClient), "signature": encode(signature)}})
	if err != nil {
		t.Fatal(err)
	}
	assertionRequest := httptest.NewRequest("POST", origin+"/step-up", bytes.NewReader(assertionBody))
	assertionRequest.Header.Set("Content-Type", "application/json")
	verified, err := wa.FinishLogin(user, *loginSession, assertionRequest)
	if err != nil || !verified.Flags.UserVerified {
		t.Fatalf("valid UV assertion: %+v %v", verified, err)
	}
	assertionData[32] = 0x01 // remove User Verification while retaining UP.
	clientHash = sha256.Sum256(assertionClient)
	signed = append(append([]byte{}, assertionData...), clientHash[:]...)
	signedHash = sha256.Sum256(signed)
	signature, err = ecdsa.SignASN1(rand.Reader, key, signedHash[:])
	if err != nil {
		t.Fatal(err)
	}
	assertionBody, err = json.Marshal(map[string]any{"id": encode(credentialID), "rawId": encode(credentialID), "type": "public-key", "response": map[string]any{"authenticatorData": encode(assertionData), "clientDataJSON": encode(assertionClient), "signature": encode(signature)}})
	if err != nil {
		t.Fatal(err)
	}
	assertionRequest = httptest.NewRequest("POST", origin+"/step-up", bytes.NewReader(assertionBody))
	assertionRequest.Header.Set("Content-Type", "application/json")
	if _, err = wa.FinishLogin(user, *loginSession, assertionRequest); err == nil {
		t.Fatal("assertion without User Verification accepted")
	}
}
