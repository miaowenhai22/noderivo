package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// CLIGrantIdentity stays in process memory. A browser approval cannot be
// converted into a tunnel without this request's secret and signing key.
type CLIGrantIdentity struct {
	ID         string
	Secret     string
	PrivateKey ed25519.PrivateKey
}

type CLIGrantProof struct {
	GrantID   string
	Secret    string
	Nonce     string
	Signature string
}

type cliGrantRequest struct {
	RequestID string    `json:"request_id"`
	VerifyURL string    `json:"verify_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (c *Client) requestCLIGrant(ctx context.Context, plan ConnectPlan, out io.Writer) (*CLIGrantIdentity, error) {
	if plan.Component.ID == "" || plan.ServiceID == "" {
		return nil, errors.New("Resource and Service IDs are required for a protected connection")
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return nil, err
	}
	secret := base64.RawURLEncoding.EncodeToString(secretBytes)
	hash := sha256.Sum256([]byte(secret))
	var request cliGrantRequest
	err = c.request(ctx, http.MethodPost, "/api/v1/cli/access-grants", map[string]string{
		"resource_id": plan.Component.ID, "service_id": plan.ServiceID,
		"device_public_key": base64.RawURLEncoding.EncodeToString(publicKey),
		"secret_hash":       hex.EncodeToString(hash[:]),
	}, &request, true)
	if err != nil {
		return nil, err
	}
	if request.RequestID == "" || request.VerifyURL == "" {
		return nil, errors.New("incomplete CLI approval response")
	}
	if out != nil {
		fmt.Fprintf(out, "Approve this protected Resource in your browser:\n%s\nWaiting for Passkey approval...\n", request.VerifyURL)
	}
	for {
		var status struct {
			Approved  bool      `json:"approved"`
			ExpiresAt time.Time `json:"expires_at"`
		}
		if err := c.request(ctx, http.MethodGet, "/api/v1/cli/access-grants/"+request.RequestID, nil, &status, true); err != nil {
			return nil, err
		}
		if status.Approved {
			return &CLIGrantIdentity{ID: request.RequestID, Secret: secret, PrivateKey: privateKey}, nil
		}
		if time.Now().After(request.ExpiresAt) {
			return nil, errors.New("CLI browser approval expired")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (g *CLIGrantIdentity) proof(serviceID string) (*CLIGrantProof, error) {
	if g == nil {
		return nil, nil
	}
	nonceBytes := make([]byte, 24)
	if _, err := rand.Read(nonceBytes); err != nil {
		return nil, err
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes)
	signature := ed25519.Sign(g.PrivateKey, []byte(g.ID+"\n"+serviceID+"\n"+nonce))
	return &CLIGrantProof{GrantID: g.ID, Secret: g.Secret, Nonce: nonce, Signature: base64.RawURLEncoding.EncodeToString(signature)}, nil
}
