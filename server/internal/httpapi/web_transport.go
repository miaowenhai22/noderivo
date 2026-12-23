package httpapi

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
	serverTunnel "github.com/miaonex/noderivo/server/internal/tunnel"
)

// These Server-only methods are intentionally not registered as HTTP routes.
// A later Browser Access Session handler must authenticate before calling them.
func (a *API) webAccessStore() (store.WebAccessStore, error) {
	webStore, ok := a.store.(store.WebAccessStore)
	if !ok {
		return nil, errors.New("web access store unavailable")
	}
	return webStore, nil
}

func (a *API) confirmResourceHTTP(ctx context.Context, user domain.User, resourceID, serviceID string) (store.HTTPProfile, error) {
	webStore, err := a.webAccessStore()
	if err != nil {
		return store.HTTPProfile{}, err
	}
	profile, err := webStore.ConfirmHTTPProfile(store.WithWorkspace(ctx, user.WorkspaceID), resourceID, serviceID, user.ID)
	if err == nil {
		a.tunnels.CloseResource(resourceID)
	}
	return profile, err
}

func (a *API) disableResourceHTTP(ctx context.Context, user domain.User, resourceID string) error {
	webStore, err := a.webAccessStore()
	if err != nil {
		return err
	}
	if err := webStore.DisableHTTPProfile(store.WithWorkspace(ctx, user.WorkspaceID), resourceID, user.ID); err != nil {
		return err
	}
	a.tunnels.CloseResource(resourceID)
	return nil
}

// dialResourceHTTP derives the endpoint only from an approved scoped Profile,
// creates a durable user/Resource Audit, and then joins the existing Tunnel.
// The returned net.Conn is used only by the restricted HTTP/1.1 Transport.
func (a *API) dialResourceHTTP(ctx context.Context, user domain.User, resourceID string, authenticatedAt time.Time, accessSessionID string, readIdleTimeout time.Duration) (net.Conn, error) {
	in, err := a.prepareWebDial(ctx, user, resourceID, authenticatedAt, accessSessionID, readIdleTimeout)
	if err != nil {
		return nil, err
	}
	webStore, _ := a.webAccessStore()
	auditID := in.AuditID
	result, err := a.tunnels.DialClient(ctx, in)
	if err != nil {
		if result.TunnelSessionID == "" {
			a.finalizeWebDialFailure(webStore, auditID, webDialFailureReason(err))
		}
		return nil, err
	}
	return result.Conn, nil
}

// Keep the same audit reason for direct and gateway-mediated web access.
func webDialFailureReason(err error) string {
	switch {
	case errors.Is(err, serverTunnel.ErrOfficialQuota):
		return "official_workspace_quota"
	case errors.Is(err, serverTunnel.ErrAgentOffline):
		return "agent_offline"
	case errors.Is(err, serverTunnel.ErrWebLimit):
		return "web_limit"
	case errors.Is(err, serverTunnel.ErrWebRateLimit):
		return "web_rate_limit"
	case errors.Is(err, serverTunnel.ErrUserRevoked):
		return "user_revoked"
	default:
		return "dial_failed"
	}
}

// A pooled connection can win the race with the audited dial. Cancellation
// of the follow-up lookup is not evidence that the target changed.
func webRecheckFailureReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "dial_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "dial_timeout"
	case errors.Is(err, store.ErrNotFound):
		return "target_changed"
	default:
		return "recheck_failed"
	}
}

func (a *API) finalizeWebDialFailure(webStore store.WebAccessStore, auditID, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := webStore.FinalizeWebAccessAudit(ctx, auditID, "FAILED", reason, "", 0, 0); err != nil {
		a.logger.Warn("finalize failed web dial audit", "audit_id", auditID, "error", err)
	}
}

func (a *API) prepareWebDial(ctx context.Context, user domain.User, resourceID string, authenticatedAt time.Time, accessSessionID string, readIdleTimeout time.Duration) (serverTunnel.WebDialInput, error) {
	webStore, err := a.webAccessStore()
	if err != nil {
		return serverTunnel.WebDialInput{}, err
	}
	scoped := store.WithWorkspace(ctx, user.WorkspaceID)
	profile, service, err := webStore.GetApprovedHTTPProfile(scoped, resourceID)
	if err != nil {
		return serverTunnel.WebDialInput{}, err
	}
	if profile.WorkspaceID != user.WorkspaceID {
		return serverTunnel.WebDialInput{}, store.ErrNotFound
	}
	endpoint, err := a.relayEndpoint(service, resourceID)
	if err != nil {
		return serverTunnel.WebDialInput{}, err
	}
	route, err := a.nodeGateway(scoped, user.WorkspaceID, service.NodeID)
	if err != nil {
		return serverTunnel.WebDialInput{}, err
	}
	auditID, err := webStore.CreateWebAccessAudit(scoped, user.ID, resourceID, accessSessionID)
	if err != nil {
		return serverTunnel.WebDialInput{}, err
	}
	// Audit insertion rechecks the Profile. Re-read before opening a socket so
	// a concurrent reconfirmation or target change fails closed.
	current, _, err := webStore.GetApprovedHTTPProfile(scoped, resourceID)
	if err == nil && (current.Revision != profile.Revision || current.ServiceID != service.ID) {
		err = store.ErrNotFound
	}
	if err != nil {
		a.finalizeWebDialFailure(webStore, auditID, webRecheckFailureReason(err))
		return serverTunnel.WebDialInput{}, err
	}
	return serverTunnel.WebDialInput{
		WorkspaceID: user.WorkspaceID, Gateway: route, NodeID: service.NodeID, ServiceID: service.ID, ResourceID: resourceID,
		UserID: user.ID, AuditID: auditID, RelayURL: "/api/tunnels/relay",
		Endpoint: endpoint, AuthenticatedAt: authenticatedAt, ReadIdleTimeout: readIdleTimeout,
	}, nil
}
