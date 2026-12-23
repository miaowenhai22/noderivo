package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/id"
	"github.com/miaonex/noderivo/server/internal/store"
	serverTunnel "github.com/miaonex/noderivo/server/internal/tunnel"
)

const (
	sessionCookie = "noderivo_session"
	csrfCookie    = "noderivo_csrf"
)

type API struct {
	gatewayHealth       sync.Map // configured ID -> latest bounded status probe
	scheduler           scheduler
	mailKey             []byte
	publicMail          *accountMail
	allowSignup         bool
	requireAdminEmail   bool
	allowOwnerRecovery  bool
	edge                *browserEdge
	gateways            map[string]serverTunnel.Gateway
	store               store.Store
	logger              *slog.Logger
	adminUsername       string
	passwordHash        []byte
	sessionTTL          time.Duration
	cookieSecure        bool
	offlineThreshold    time.Duration
	dataStaleThreshold  time.Duration
	agentReleaseVersion string
	buildVersion        string
	buildGitCommit      string
	buildTime           string
	limiter             *loginLimiter
	tunnels             *serverTunnel.Manager
	clientIPs           clientIPResolver
	access              *accessRegistry
	accessRates         *accessRateLimiter
	accessZone          string
	consoleOrigin       string
	passkeys            *webauthn.WebAuthn
	socketTargets       map[string]socketTarget
	refreshMu           sync.Mutex
	refreshingNodes     map[string]bool
}

type userKey struct{}

func currentUser(r *http.Request) domain.User { return r.Context().Value(userKey{}).(domain.User) }

func New(st store.Store, logger *slog.Logger, username, passwordHash string, ttl time.Duration, secure bool, thresholds ...time.Duration) *API {
	offline, stale := 90*time.Second, 90*time.Second
	if len(thresholds) > 0 {
		offline = thresholds[0]
	}
	if len(thresholds) > 1 {
		stale = thresholds[1]
	}
	a := &API{store: st, logger: logger, adminUsername: username, passwordHash: []byte(passwordHash), sessionTTL: ttl, cookieSecure: secure, offlineThreshold: offline, dataStaleThreshold: stale, agentReleaseVersion: "0.1.0-dev", buildVersion: "dev", buildGitCommit: "unknown", buildTime: "unknown", limiter: newLoginLimiter(), access: newAccessRegistry(), accessRates: newAccessRateLimiter()}
	a.tunnels = serverTunnel.NewManager(60*time.Second, serverTunnel.Hooks{
		Connected: func(auditID, tokenID, sessionID string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := st.ActivateRelayTunnelAudit(ctx, auditID, tokenID, sessionID); err != nil {
				logger.Warn("activate relay audit", "audit_id", auditID, "error", err)
			}
		},
		Finalized: func(auditID, status, reason, sessionID string, bytesUp, bytesDown int64) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := st.FinalizeRelayTunnelAudit(ctx, auditID, status, reason, sessionID, bytesUp, bytesDown); err != nil {
				logger.Warn("finalize relay audit", "audit_id", auditID, "error", err)
			}
		},
		WebConnected: func(auditID, sessionID string) error {
			webStore, ok := st.(store.WebAccessStore)
			if !ok {
				return errors.New("web audit store unavailable")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := webStore.ActivateWebAccessAudit(ctx, auditID, sessionID); err != nil {
				logger.Warn("activate web transport audit", "audit_id", auditID, "error", err)
				return err
			}
			return nil
		},
		WebFinalized: func(auditID, status, reason, sessionID string, bytesUp, bytesDown int64) {
			webStore, ok := st.(store.WebAccessStore)
			if !ok {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := webStore.FinalizeWebAccessAudit(ctx, auditID, status, reason, sessionID, bytesUp, bytesDown); err != nil {
				logger.Warn("finalize web transport audit", "audit_id", auditID, "error", err)
			}
		},
	})
	return a
}

func (a *API) SetBuildInfo(version, gitCommit, buildTime string) {
	a.buildVersion = buildValue(version, "dev")
	a.buildGitCommit = buildValue(gitCommit, "unknown")
	a.buildTime = buildValue(buildTime, "unknown")
}

func buildValue(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 200 {
		return fallback
	}
	return value
}

func (a *API) SetAgentReleaseVersion(version string) {
	version = strings.TrimSpace(version)
	if version != "" && len(version) <= 100 {
		a.agentReleaseVersion = version
	}
}

func (a *API) SetTrustedProxyCIDRs(prefixes []netip.Prefix) {
	a.clientIPs = newClientIPResolver(prefixes)
}

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/gateway/web/permit", a.gatewayPermit)
	mux.HandleFunc("GET /api/v1/gateway/web/permit/v2", a.gatewayPermitV2)
	mux.HandleFunc("POST /api/v1/gateway/web/dial", a.gatewayWebDial)
	mux.HandleFunc("GET /api/v1/gateway/ingress", a.ingress)
	mux.Handle("PUT /api/v1/admin/gateways/{gateway}/policy", a.auth(a.adminOnly(http.HandlerFunc(a.setGatewayPriority)), true))
	mux.HandleFunc("POST /api/v1/gateway/web/bootstrap", a.gatewayBootstrap)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/v1/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"version":    a.buildVersion,
			"git_commit": a.buildGitCommit,
			"build_time": a.buildTime,
		})
	})
	mux.HandleFunc("GET /api/v1/auth/options", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		mail, signup, err := a.effectiveMail(r.Context())
		if err != nil {
			a.internalError(w, r, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"signup": signup, "recovery": mail != nil})
	})
	mux.HandleFunc("POST /api/v1/auth/email/{purpose}/request", a.requestAccountMail)
	mux.HandleFunc("POST /api/v1/auth/email/{purpose}/complete", a.completeAccountMail)
	mux.HandleFunc("POST /api/v1/auth/login", a.login)
	mux.HandleFunc("POST /api/v1/cli/login", a.cliLogin)
	mux.Handle("GET /api/v1/cli/whoami", a.cliAuth(http.HandlerFunc(a.cliWhoami)))
	mux.Handle("GET /api/v1/cli/workspaces", a.cliAuth(http.HandlerFunc(a.listAccessibleWorkspaces)))
	mux.Handle("DELETE /api/v1/cli/token", a.cliAuth(http.HandlerFunc(a.cliLogout)))
	mux.Handle("GET /api/v1/cli/businesses", a.cliAuth(http.HandlerFunc(a.cliBusinesses)))
	mux.Handle("GET /api/v1/cli/resources", a.cliAuth(http.HandlerFunc(a.cliResources)))
	mux.Handle("GET /api/v1/cli/servers", a.cliAuth(http.HandlerFunc(a.cliServers)))
	mux.Handle("GET /api/v1/cli/businesses/{business}/components", a.cliAuth(http.HandlerFunc(a.cliBusinessComponents)))
	mux.Handle("GET /api/v1/cli/connect", a.cliAuth(http.HandlerFunc(a.cliBusinessConnectPlan)))
	mux.Handle("GET /api/v1/cli/devices", a.cliAuth(http.HandlerFunc(a.cliDevices)))
	mux.Handle("POST /api/v1/cli/tunnels", a.cliAuth(http.HandlerFunc(a.createTunnelAudit)))
	mux.Handle("PATCH /api/v1/cli/tunnels/{id}", a.cliAuth(http.HandlerFunc(a.updateTunnelAudit)))
	mux.Handle("POST /api/v1/tunnel-sessions", a.cliAuth(http.HandlerFunc(a.createTunnelSession)))
	mux.Handle("POST /api/v1/cli/access-grants", a.cliAuth(http.HandlerFunc(a.createCLIGrantRequest)))
	mux.Handle("GET /api/v1/cli/access-grants/{id}", a.cliAuth(http.HandlerFunc(a.getCLIGrantStatus)))
	mux.Handle("GET /api/v1/tunnel-sessions/{id}", a.cliAuth(http.HandlerFunc(a.getTunnelSession)))
	mux.Handle("POST /api/tunnel-sessions", a.cliAuth(http.HandlerFunc(a.createTunnelSession)))
	mux.Handle("GET /api/tunnel-sessions/{id}", a.cliAuth(http.HandlerFunc(a.getTunnelSession)))
	mux.Handle("POST /api/v1/agent/heartbeat", a.agentAuth(http.HandlerFunc(a.heartbeat)))
	mux.Handle("POST /api/v1/agent/report", a.agentAuth(http.HandlerFunc(a.report)))
	mux.Handle("GET /api/v1/agent/gateways", a.agentAuth(http.HandlerFunc(a.gatewayChoices)))
	mux.Handle("GET /api/v1/cli/gateways", a.cliAuth(http.HandlerFunc(a.gatewayChoices)))
	mux.Handle("GET /api/v1/agent/control", a.agentAuth(http.HandlerFunc(a.agentControl)))
	if a.gateways == nil {
		mux.HandleFunc("GET /api/v1/tunnels/relay", a.tunnelRelay)
		mux.HandleFunc("GET /api/tunnels/relay", a.tunnelRelay)
	}
	mux.Handle("POST /api/v1/auth/logout", a.auth(http.HandlerFunc(a.logout), true))
	mux.Handle("GET /api/v1/auth/passkeys", a.auth(http.HandlerFunc(a.listPasskeys), false))
	mux.Handle("GET /api/v1/access-grants/{id}", a.auth(http.HandlerFunc(a.getCLIGrantApproval), false))
	mux.Handle("POST /api/v1/access-grants/{id}/approve", a.auth(http.HandlerFunc(a.approveCLIGrant), true))
	mux.Handle("POST /api/v1/auth/passkeys/registration", a.auth(http.HandlerFunc(a.beginPasskeyRegistration), true))
	mux.Handle("POST /api/v1/auth/passkeys/registration/{challenge_id}", a.auth(http.HandlerFunc(a.finishPasskeyRegistration), true))
	mux.Handle("POST /api/v1/auth/passkeys/step-up", a.auth(http.HandlerFunc(a.beginPasskeyStepUp), true))
	mux.Handle("POST /api/v1/auth/passkeys/step-up/{challenge_id}", a.auth(http.HandlerFunc(a.finishPasskeyStepUp), true))
	mux.Handle("DELETE /api/v1/auth/passkeys/{id}", a.auth(http.HandlerFunc(a.revokePasskey), true))
	mux.Handle("POST /api/v1/auth/passkeys/recovery", a.auth(http.HandlerFunc(a.recoverPasskeys), true))
	mux.Handle("GET /api/v1/workspaces/{id}/settings", a.auth(http.HandlerFunc(a.workspaceSettings), false))
	mux.Handle("PATCH /api/v1/workspaces/{id}/settings", a.auth(http.HandlerFunc(a.workspaceSettings), true))
	mux.Handle("PUT /api/v1/workspaces/{id}/gateway", a.auth(http.HandlerFunc(a.workspaceSettings), true))
	mux.Handle("PUT /api/v1/workspaces/{id}/nodes/{node}/gateway", a.auth(http.HandlerFunc(a.workspaceSettings), true))
	mux.Handle("GET /api/v1/workspaces", a.auth(http.HandlerFunc(a.listAccessibleWorkspaces), false))
	mux.Handle("POST /api/v1/auth/workspace", a.auth(http.HandlerFunc(a.switchWorkspace), true))
	mux.Handle("GET /api/v1/workspaces/{id}/members", a.auth(http.HandlerFunc(a.listWorkspaceMembers), false))
	mux.Handle("POST /api/v1/workspaces/{id}/members", a.auth(http.HandlerFunc(a.addWorkspaceMember), true))
	mux.Handle("DELETE /api/v1/workspaces/{id}/members/{user_id}", a.auth(http.HandlerFunc(a.removeWorkspaceMember), true))
	mux.Handle("GET /api/v1/resource-http-profiles", a.auth(http.HandlerFunc(a.listResourceHTTPProfiles), false))
	mux.Handle("GET /api/v1/resources/{id}/access-policy", a.auth(http.HandlerFunc(a.getResourceAccessPolicy), false))
	mux.Handle("PATCH /api/v1/resources/{id}/access-policy", a.auth(http.HandlerFunc(a.setResourceAccessPolicy), true))
	mux.Handle("POST /api/v1/resources/{id}/http-profile", a.auth(http.HandlerFunc(a.confirmResourceHTTPProfile), true))
	mux.Handle("DELETE /api/v1/resources/{id}/http-profile", a.auth(http.HandlerFunc(a.disableResourceHTTPProfile), true))
	mux.Handle("POST /api/v1/resources/{id}/web-access-sessions", a.auth(http.HandlerFunc(a.createWebAccessSession), true))
	mux.Handle("DELETE /api/v1/web-access-sessions/{id}", a.auth(http.HandlerFunc(a.deleteWebAccessSession), true))
	mux.Handle("GET /api/v1/auth/me", a.auth(http.HandlerFunc(a.me), false))
	mux.Handle("GET /api/v1/auth/recovery-email", a.auth(http.HandlerFunc(a.getRecoveryEmail), false))
	mux.Handle("POST /api/v1/auth/recovery-email/request", a.auth(http.HandlerFunc(a.requestRecoveryEmail), true))
	mux.Handle("POST /api/v1/auth/recovery-email/confirm", a.auth(http.HandlerFunc(a.confirmRecoveryEmail), true))
	mux.Handle("POST /api/v1/auth/password", a.auth(http.HandlerFunc(a.changePassword), true))
	mux.Handle("GET /api/v1/audits", a.auth(http.HandlerFunc(a.listAudits), false))
	mux.Handle("DELETE /api/v1/admin/workspaces/{id}", a.auth(a.adminOnly(http.HandlerFunc(a.deleteUnusedWorkspace)), true))
	mux.Handle("GET /api/v1/admin/workspaces", a.auth(a.adminOnly(http.HandlerFunc(a.listManagedWorkspaces)), false))
	mux.Handle("POST /api/v1/admin/workspaces", a.auth(a.adminOnly(http.HandlerFunc(a.createWorkspace)), true))
	mux.Handle("POST /api/v1/admin/workspaces/{id}/owner", a.auth(a.adminOnly(http.HandlerFunc(a.changeWorkspaceOwner)), true))
	mux.Handle("POST /api/v1/workspaces/{id}/owner", a.auth(http.HandlerFunc(a.changeWorkspaceOwner), true))
	mux.Handle("PUT /api/v1/admin/gateways/{gateway}/priority", a.auth(a.adminOnly(http.HandlerFunc(a.setGatewayPriority)), true))
	mux.Handle("GET /api/v1/admin/mail", a.auth(a.adminOnly(http.HandlerFunc(a.platformMail)), false))
	mux.Handle("POST /api/v1/admin/mail/{action}", a.auth(a.adminOnly(http.HandlerFunc(a.platformMail)), true))
	mux.Handle("GET /api/v1/admin/users", a.auth(a.adminOnly(http.HandlerFunc(a.listUsers)), false))
	mux.Handle("POST /api/v1/admin/users", a.auth(a.adminOnly(http.HandlerFunc(a.createUser)), true))
	mux.Handle("PATCH /api/v1/admin/users/{id}/email", a.auth(a.adminOnly(http.HandlerFunc(a.setUserEmail)), true))
	mux.Handle("PATCH /api/v1/admin/users/{id}/status", a.auth(a.adminOnly(http.HandlerFunc(a.setUserStatus)), true))
	mux.Handle("POST /api/v1/admin/users/{id}/password", a.auth(a.adminOnly(http.HandlerFunc(a.resetUserPassword)), true))
	mux.Handle("GET /api/v1/overview", a.auth(http.HandlerFunc(a.overview), false))
	mux.Handle("GET /api/v1/problems", a.auth(http.HandlerFunc(a.listProblems), false))
	mux.Handle("PUT /api/v1/problems/{id}/acknowledgement", a.auth(http.HandlerFunc(a.acknowledgeProblem), true))
	mux.Handle("DELETE /api/v1/problems/{id}/acknowledgement", a.auth(http.HandlerFunc(a.unacknowledgeProblem), true))
	mux.Handle("GET /api/v1/nodes", a.auth(http.HandlerFunc(a.listNodes), false))
	mux.Handle("GET /api/v1/business-rules", a.auth(http.HandlerFunc(a.listBusinessRules), false))
	mux.Handle("PUT /api/v1/business-rules/{entryKey}", a.auth(http.HandlerFunc(a.upsertBusinessRule), true))
	mux.Handle("DELETE /api/v1/business-rules/{entryKey}", a.auth(http.HandlerFunc(a.deleteBusinessRule), true))
	mux.Handle("GET /api/v1/businesses", a.auth(http.HandlerFunc(a.listBusinesses), false))
	mux.Handle("POST /api/v1/businesses", a.auth(http.HandlerFunc(a.createBusiness), true))
	mux.Handle("PATCH /api/v1/businesses/{slug}", a.auth(http.HandlerFunc(a.updateBusiness), true))
	mux.Handle("DELETE /api/v1/businesses/{slug}", a.auth(http.HandlerFunc(a.deleteBusiness), true))
	mux.Handle("GET /api/v1/businesses/{slug}", a.auth(http.HandlerFunc(a.getBusiness), false))
	mux.Handle("GET /api/v1/businesses/{slug}/resources", a.auth(http.HandlerFunc(a.listBusinessResources), false))
	mux.Handle("GET /api/v1/businesses/{business}/resources/{resource}/actions/{action}/connect", a.auth(http.HandlerFunc(a.resourceConnectPlan), false))
	mux.Handle("GET /api/v1/businesses/{slug}/components", a.auth(http.HandlerFunc(a.listBusinessComponents), false))
	mux.Handle("GET /api/v1/components/{id}", a.auth(http.HandlerFunc(a.getComponent), false))
	mux.Handle("GET /api/v1/businesses/{business}/components/{component}/capabilities/{capability}/connect", a.auth(http.HandlerFunc(a.businessConnectPlan), false))
	mux.Handle("GET /api/v1/service-candidates", a.auth(http.HandlerFunc(a.listServiceCandidates), false))
	mux.Handle("GET /api/v1/service-candidates/{id}", a.auth(http.HandlerFunc(a.getServiceCandidate), false))
	mux.Handle("POST /api/v1/service-candidates/{id}/classify", a.auth(http.HandlerFunc(a.classifyServiceCandidate), true))
	mux.Handle("POST /api/v1/service-candidates/{id}/ignore", a.auth(http.HandlerFunc(a.ignoreServiceCandidate), true))
	mux.Handle("GET /api/v1/discovery", a.auth(http.HandlerFunc(a.listServiceCandidates), false))
	mux.Handle("POST /api/v1/discovery/{id}/add", a.auth(http.HandlerFunc(a.classifyServiceCandidate), true))
	mux.Handle("POST /api/v1/discovery/{id}/ignore", a.auth(http.HandlerFunc(a.ignoreServiceCandidate), true))
	mux.Handle("POST /api/v1/discovery/{id}/restore", a.auth(http.HandlerFunc(a.restoreServiceCandidate), true))
	mux.Handle("GET /api/v1/resources", a.auth(http.HandlerFunc(a.listResources), false))
	mux.Handle("GET /api/v1/resources/{id}", a.auth(http.HandlerFunc(a.getResource), false))
	mux.Handle("PATCH /api/v1/resources/{id}", a.auth(http.HandlerFunc(a.updateResource), true))
	mux.Handle("PATCH /api/v1/resources/{id}/display-name", a.auth(http.HandlerFunc(a.setResourceLabel), true))
	mux.Handle("PATCH /api/v1/resources/{id}/flags", a.auth(http.HandlerFunc(a.setResourceFlags), true))
	mux.Handle("DELETE /api/v1/resources/{id}", a.auth(http.HandlerFunc(a.archiveResource), true))
	mux.Handle("PATCH /api/v1/resources/{id}/businesses", a.auth(http.HandlerFunc(a.setResourceBusiness), true))
	mux.Handle("PUT /api/v1/resources/{id}/businesses", a.auth(http.HandlerFunc(a.replaceResourceBusinesses), true))
	mux.Handle("GET /api/v1/resources/{resource}/actions/{action}/connect", a.auth(http.HandlerFunc(a.resourceConnectPlan), false))
	mux.Handle("POST /api/v1/nodes", a.auth(http.HandlerFunc(a.createNode), true))
	mux.Handle("GET /api/v1/nodes/{id}", a.auth(http.HandlerFunc(a.getNode), false))
	mux.Handle("GET /api/v1/nodes/{id}/metrics", a.auth(http.HandlerFunc(a.getNodeMetrics), false))
	mux.Handle("GET /api/v1/nodes/{id}/workloads", a.auth(http.HandlerFunc(a.getNodeWorkloads), false))
	mux.Handle("GET /api/v1/nodes/{id}/containers", a.auth(http.HandlerFunc(a.getNodeContainers), false))
	mux.Handle("GET /api/v1/nodes/{id}/impact", a.auth(http.HandlerFunc(a.getNodeImpact), false))
	mux.Handle("GET /api/v1/nodes/{id}/events", a.auth(http.HandlerFunc(a.getNodeEvents), false))
	mux.Handle("POST /api/v1/nodes/{id}/agent-upgrade", a.auth(http.HandlerFunc(a.upgradeNodeAgent), true))
	mux.Handle("POST /api/v1/nodes/{id}/refresh-report", a.auth(http.HandlerFunc(a.refreshNodeReport), true))
	mux.Handle("GET /api/v1/containers/{id}", a.auth(http.HandlerFunc(a.getContainer), false))
	mux.Handle("PATCH /api/v1/nodes/{id}", a.auth(http.HandlerFunc(a.updateNode), true))
	mux.Handle("DELETE /api/v1/nodes/{id}", a.auth(http.HandlerFunc(a.deleteNode), true))
	mux.Handle("POST /api/v1/nodes/{id}/token", a.auth(http.HandlerFunc(a.replaceToken), true))
	mux.Handle("DELETE /api/v1/nodes/{id}/token", a.auth(http.HandlerFunc(a.revokeToken), true))
	return a.recoverAndLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.isAccessHost(r.Host) {
			if a.gateways != nil {
				http.NotFound(w, r)
				return
			}
			a.serveAccess(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	client := clientIP(r)
	if !a.limiter.allow(client, time.Now()) {
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "too many login attempts")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	user, hash, lookupErr := a.store.AuthenticateUser(r.Context(), input.Username)
	if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
		a.internalError(w, r, lookupErr)
		return
	}
	if lookupErr != nil {
		hash = string(a.passwordHash)
	}
	passwordOK := bcrypt.CompareHashAndPassword([]byte(hash), []byte(input.Password)) == nil
	if lookupErr != nil || !passwordOK {
		a.limiter.fail(client, time.Now())
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
		return
	}
	a.limiter.success(client)
	sessionToken, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	csrfToken, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	expires := time.Now().Add(a.sessionTTL)
	if err := a.store.CreateSession(r.Context(), digest(sessionToken), digest(csrfToken), user.ID, expires, hash); err != nil {
		if errors.Is(err, store.ErrInvalidCredentials) {
			writeError(w, 401, "invalid_credentials", "invalid username or password")
			return
		}
		a.internalError(w, r, err)
		return
	}
	a.setCookie(w, sessionCookie, sessionToken, expires, true)
	a.setCookie(w, csrfCookie, csrfToken, expires, false)
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "username": user.Username, "role": user.Role, "csrf_token": csrfToken})
}

func (a *API) cliLogin(w http.ResponseWriter, r *http.Request) {
	client := clientIP(r)
	if !a.limiter.allow(client, time.Now()) {
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "too many login attempts")
		return
	}
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Name     string `json:"name"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	user, hash, lookupErr := a.store.AuthenticateUser(r.Context(), input.Username)
	if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
		a.internalError(w, r, lookupErr)
		return
	}
	if lookupErr != nil {
		hash = string(a.passwordHash)
	}
	passwordOK := bcrypt.CompareHashAndPassword([]byte(hash), []byte(input.Password)) == nil
	if lookupErr != nil || !passwordOK {
		a.limiter.fail(client, time.Now())
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
		return
	}
	a.limiter.success(client)
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = "noderivo-cli"
	}
	if len(name) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_name", "token name must contain at most 100 characters")
		return
	}
	token, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	expires := time.Now().Add(30 * 24 * time.Hour)
	if _, err := a.store.CreateCLIToken(r.Context(), name, digest(token), user.ID, expires, hash); err != nil {
		if errors.Is(err, store.ErrInvalidCredentials) {
			writeError(w, 401, "invalid_credentials", "invalid username or password")
			return
		}
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": token, "username": user.Username, "expires_at": expires})
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	cookie, _ := r.Cookie(sessionCookie)
	if cookie != nil {
		hash := digest(cookie.Value)
		_ = a.store.DeleteSession(r.Context(), hash)
		a.access.revokeConsole(hash)
		a.tunnels.CloseConsole(hash, "console_logout")
	}
	a.clearCookie(w, sessionCookie, true)
	a.clearCookie(w, csrfCookie, false)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentUser(r))
}

func (a *API) overview(w http.ResponseWriter, r *http.Request) {
	overview, err := a.store.GetOverview(r.Context(), a.offlineThreshold, a.dataStaleThreshold)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	overview.Attention, err = a.attentionCount(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, overview)
}

func (a *API) listProblems(w http.ResponseWriter, r *http.Request) {
	limit := boundedInt(r.URL.Query().Get("limit"), 100, 1, 200)
	offset := boundedInt(r.URL.Query().Get("offset"), 0, 0, 1_000_000)
	problems, err := a.store.ListProblems(r.Context(), limit, offset, a.offlineThreshold, a.dataStaleThreshold)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": problems, "limit": limit, "offset": offset})
}

type problemAcknowledgementStore interface {
	SetProblemAcknowledged(context.Context, string, string, bool) (bool, error)
}

func (a *API) setProblemAcknowledgement(w http.ResponseWriter, r *http.Request, acknowledged bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_problem", "valid problem ID required")
		return
	}
	s, ok := a.store.(problemAcknowledgementStore)
	if !ok {
		a.internalError(w, r, errors.New("problem acknowledgement unavailable"))
		return
	}
	found, err := s.SetProblemAcknowledged(r.Context(), id, currentUser(r).ID, acknowledged)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "problem_not_found", "current problem not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) acknowledgeProblem(w http.ResponseWriter, r *http.Request) {
	a.setProblemAcknowledgement(w, r, true)
}
func (a *API) unacknowledgeProblem(w http.ResponseWriter, r *http.Request) {
	a.setProblemAcknowledgement(w, r, false)
}

func (a *API) listNodes(w http.ResponseWriter, r *http.Request) {
	limit := boundedInt(r.URL.Query().Get("limit"), 50, 1, 100)
	offset := boundedInt(r.URL.Query().Get("offset"), 0, 0, 1_000_000)
	nodes, err := a.store.ListNodes(r.Context(), limit, offset)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	for i := range nodes {
		if err := a.enrichNode(r.Context(), &nodes[i]); err != nil {
			a.internalError(w, r, err)
			return
		}
	}
	rules, err := a.store.ListBusinessGroupingRules(r.Context())
	if err != nil {
		http.Error(w, "failed to load business rules", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nodes, "business_systems": deriveBusinessSystems(nodes, rules), "limit": limit, "offset": offset})
}

func (a *API) cliServers(w http.ResponseWriter, r *http.Request) {
	nodes, err := a.store.ListNodes(r.Context(), 10_000, 0)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	for i := range nodes {
		a.setNodeStatus(&nodes[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": nodes})
}

func (a *API) listBusinessRules(w http.ResponseWriter, r *http.Request) {
	rules, err := a.store.ListBusinessGroupingRules(r.Context())
	if err != nil {
		http.Error(w, "failed to load business rules", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rules})
}

func (a *API) upsertBusinessRule(w http.ResponseWriter, r *http.Request) {
	entryKey := strings.TrimSpace(r.PathValue("entryKey"))
	if entryKey == "" {
		http.Error(w, "entry key is required", http.StatusBadRequest)
		return
	}
	var input domain.BusinessGroupingRule
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&input); err != nil {
		http.Error(w, "invalid rule", http.StatusBadRequest)
		return
	}
	input.EntryKey, input.BusinessID, input.Name = entryKey, strings.TrimSpace(input.BusinessID), strings.TrimSpace(input.Name)
	if input.BusinessID == "" {
		http.Error(w, "business_id is required", http.StatusBadRequest)
		return
	}
	if err := a.store.UpsertBusinessGroupingRule(r.Context(), input); err != nil {
		http.Error(w, "failed to save rule", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, input)
}

func (a *API) deleteBusinessRule(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteBusinessGroupingRule(r.Context(), r.PathValue("entryKey")); err != nil {
		http.Error(w, "failed to delete rule", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) createNode(w http.ResponseWriter, r *http.Request) {
	in, ok := readNodeInput(w, r)
	if !ok {
		return
	}
	node, err := a.store.CreateNode(r.Context(), in)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.enrichNode(r.Context(), &node); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

func (a *API) listServiceCandidates(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListServiceCandidates(r.Context(), r.URL.Query().Get("state"))
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) getServiceCandidate(w http.ResponseWriter, r *http.Request) {
	item, err := a.store.GetServiceCandidate(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (a *API) classifyServiceCandidate(w http.ResponseWriter, r *http.Request) {
	var input domain.CandidateClassificationInput
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.Mode = strings.TrimSpace(input.Mode)
	input.ComponentID = strings.TrimSpace(input.ComponentID)
	input.Name = strings.TrimSpace(input.Name)
	input.Slug = strings.ToLower(strings.TrimSpace(input.Slug))
	input.Kind = strings.TrimSpace(input.Kind)
	seenBusinesses := make(map[string]bool, len(input.BusinessIDs))
	for _, id := range input.BusinessIDs {
		if strings.TrimSpace(id) == "" || seenBusinesses[id] {
			writeError(w, http.StatusBadRequest, "invalid_classification", "business ids must be non-empty and unique")
			return
		}
		seenBusinesses[id] = true
	}
	if input.Mode != "new" && input.Mode != "existing" {
		writeError(w, http.StatusBadRequest, "invalid_classification", "classification mode is required")
		return
	}
	if input.Mode == "new" && (len(input.Name) < 1 || len(input.Name) > 100 || !validSlug(input.Slug) || (input.Kind != "ssh" && input.Kind != "postgres")) {
		writeError(w, http.StatusBadRequest, "invalid_component", "component name, slug or kind is invalid")
		return
	}
	if input.Mode == "existing" && input.ComponentID == "" {
		writeError(w, http.StatusBadRequest, "invalid_component", "existing component id is required")
		return
	}
	component, err := a.store.ClassifyServiceCandidate(r.Context(), r.PathValue("id"), input)
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusCreated, component)
}

func (a *API) ignoreServiceCandidate(w http.ResponseWriter, r *http.Request) {
	item, err := a.store.IgnoreServiceCandidate(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (a *API) restoreServiceCandidate(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.RestoreServiceCandidate(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (a *API) listBusinesses(w http.ResponseWriter, r *http.Request) {
	if product, ok := a.store.(store.ProductStore); ok {
		businesses, err := product.ListBusinessSummaries(r.Context())
		if err != nil {
			a.internalError(w, r, err)
			return
		}
		if err := a.presentBusinessSummaries(r.Context(), businesses); err != nil {
			a.internalError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": businesses})
		return
	}
	businesses, err := a.store.ListBusinesses(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": businesses})
}

func (a *API) productStore(w http.ResponseWriter) (store.ProductStore, bool) {
	product, ok := a.store.(store.ProductStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "product_model_unavailable", "Business-first product model is unavailable")
		return nil, false
	}
	return product, true
}

func (a *API) usabilityStore(w http.ResponseWriter) (store.UsabilityStore, bool) {
	product, ok := a.store.(store.UsabilityStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "resource_model_unavailable", "Resource product model is unavailable")
		return nil, false
	}
	return product, true
}

// presentResource builds the single user-facing Resource identity shared by
// Web and CLI. Storage and transport fields remain unchanged.
func (a *API) presentResource(item *domain.Component) {
	item.DisplayName = strings.TrimSpace(item.Name)
	item.DisplayStatus = item.Status
	item.AvailableActions = make([]string, 0, len(item.Capabilities))
	for index := range item.Placements {
		placement := &item.Placements[index]
		switch placement.EndpointType {
		case "host":
			placement.DialStrategy = "host_tcp"
		case "docker":
			placement.DialStrategy = "docker_ip"
			if target, ok := a.socketTargets[placement.LegacyServiceID]; ok && target.ResourceID == item.ID && target.ServiceID == placement.LegacyServiceID && target.NodeID == placement.NodeID && target.Port == placement.EndpointPort {
				placement.DialStrategy = "docker_ip_socket_fallback"
			}
		}
	}

	locations := make([]string, 0, len(item.Placements))
	placementFresh, placementStale := false, false
	discoveryStale := item.AutoDiscovered && item.LastDiscoveredAt != nil && time.Since(*item.LastDiscoveredAt) > a.dataStaleThreshold
	postgresRunning, postgresStopped, postgresDegraded := false, false, false
	for _, placement := range item.Placements {
		location := strings.TrimSpace(placement.NodeName)
		if item.Kind == "postgres" || item.Kind == "tcp" {
			if runtime := resourceRuntimeIdentity(placement); runtime != "" && runtime != location {
				if location == "" {
					location = runtime
				} else {
					location += " / " + runtime
				}
			}
		}
		if location != "" && !hasResourceLocation(locations, location) {
			locations = append(locations, location)
		}
		if placement.NodeLastSeenAt != nil {
			if time.Since(*placement.NodeLastSeenAt) <= a.offlineThreshold && !discoveryStale {
				placementFresh = true
				switch placement.Status {
				case "RUNNING":
					postgresRunning = true
				case "STOPPED":
					postgresStopped = true
				case "DEGRADED":
					postgresDegraded = true
				}
			} else {
				placementStale = true
				if placement.Status == "STOPPED" {
					postgresStopped = true
				}
			}
		}
	}
	item.LocationSummary = strings.Join(locations, " · ")

	if genericResourceName(item.Name, item.Kind) {
		if item.Kind == "ssh" && len(item.Placements) > 0 {
			item.DisplayName = strings.TrimSpace(item.Placements[0].NodeName)
		} else if item.Kind == "postgres" && len(item.Placements) > 0 {
			item.DisplayName = resourceRuntimeIdentity(item.Placements[0])
		}
	}
	if item.DisplayLabel != "" {
		item.DisplayName = item.DisplayLabel
	}
	if item.DisplayName == "" {
		item.DisplayName = item.Slug
	}

	if item.Kind == "ssh" {
		switch {
		case placementFresh:
			item.DisplayStatus = "ONLINE"
		case placementStale:
			item.DisplayStatus = "OFFLINE"
		default:
			item.DisplayStatus = "UNKNOWN"
		}
	} else if item.Kind == "postgres" || item.Kind == "tcp" {
		// PostgreSQL runtime evidence is meaningful only while its Placement is
		// fresh. An explicit STOPPED report remains authoritative; stale RUNNING
		// evidence is presented as unreachable instead of indefinitely running.
		switch {
		case postgresRunning:
			item.DisplayStatus = "RUNNING"
		case postgresStopped:
			item.DisplayStatus = "STOPPED"
		case postgresDegraded:
			item.DisplayStatus = "DEGRADED"
		case placementStale:
			item.DisplayStatus = "UNREACHABLE"
		default:
			item.DisplayStatus = "UNKNOWN"
		}
	}

	for _, capability := range item.Capabilities {
		if capability.Status != "UNAVAILABLE" && a.resourceActionAvailable(*item, capability.Type) {
			item.AvailableActions = append(item.AvailableActions, capability.Type)
		}
	}
}

func (a *API) resourceActionAvailable(item domain.Component, action string) bool {
	for _, placement := range item.Placements {
		if item.AutoDiscovered && item.LastDiscoveredAt != nil && time.Since(*item.LastDiscoveredAt) > a.dataStaleThreshold {
			continue
		}
		if placement.EndpointType == "docker" && action != "ssh" {
			if item.ContainerNetworkMode != nil && (*item.ContainerNetworkMode == "host" || strings.HasPrefix(*item.ContainerNetworkMode, "container:")) {
				continue
			}
			if item.ListenAddress != nil {
				if ip := net.ParseIP(*item.ListenAddress); ip != nil && ip.IsLoopback() {
					continue
				}
			}
		}
		if placement.Status != "RUNNING" && placement.Status != "UNKNOWN" {
			continue
		}
		if placement.NodeLastSeenAt == nil || time.Since(*placement.NodeLastSeenAt) > a.offlineThreshold {
			continue
		}
		// Tests that exercise the pure presentation helper do not attach a
		// tunnel manager. Production availability additionally requires the
		// Agent control connection used by the real connect endpoint.
		if a.tunnels != nil && !a.tunnels.AgentOnline(placement.NodeID) {
			continue
		}
		if action == "ssh" || action == "postgres" || action == "tcp" {
			return true
		}
	}
	return false
}

func resourceNeedsAttention(item domain.Component) bool {
	switch item.DisplayStatus {
	case "OFFLINE", "UNREACHABLE", "STOPPED", "DEGRADED":
		return true
	default:
		return false
	}
}

func (a *API) presentBusinessSummaries(ctx context.Context, items []domain.BusinessSummary) error {
	product, ok := a.store.(store.UsabilityStore)
	if !ok {
		return nil
	}
	for index := range items {
		resources, err := product.ListResources(ctx, "", items[index].ID, "", false)
		if err != nil {
			return err
		}
		a.presentResources(resources)
		items[index].ResourceCount = len(resources)
		items[index].ComponentCount = len(resources)
		items[index].Health = businessHealth(resources)
	}
	return nil
}

func businessHealth(resources []domain.Component) string {
	if len(resources) == 0 {
		return "EMPTY"
	}
	for _, resource := range resources {
		if resourceNeedsAttention(resource) {
			return "ATTENTION"
		}
	}
	return "HEALTHY"
}

// attentionCount counts actionable root objects, not presentation rollups:
// explicit Resource failures, offline managed Nodes, and confirmed unresolved
// WARNING/CRITICAL problems. Node-backed failures share one node key; pending
// Discovery, empty Businesses, unknown evidence, and informational problems do
// not count.
func (a *API) attentionCount(ctx context.Context) (int, error) {
	roots := map[string]struct{}{}
	nodes, err := a.store.ListNodes(ctx, 100, 0)
	if err != nil {
		return 0, err
	}
	for index := range nodes {
		a.setNodeStatus(&nodes[index])
		if nodes[index].Status == "OFFLINE" {
			roots["node:"+nodes[index].ID] = struct{}{}
		}
	}
	if product, ok := a.store.(store.UsabilityStore); ok {
		resources, err := product.ListResources(ctx, "", "", "", false)
		if err != nil {
			return 0, err
		}
		a.presentResources(resources)
		for _, resource := range resources {
			if !resourceNeedsAttention(resource) {
				continue
			}
			key := "resource:" + resource.ID
			if resource.DisplayStatus == "OFFLINE" || resource.DisplayStatus == "UNREACHABLE" {
				for _, placement := range resource.Placements {
					if placement.NodeLastSeenAt != nil && time.Since(*placement.NodeLastSeenAt) > a.offlineThreshold {
						key = "node:" + placement.NodeID
						break
					}
				}
			}
			roots[key] = struct{}{}
		}
	}
	problems, err := a.store.ListProblems(ctx, 200, 0, a.offlineThreshold, a.dataStaleThreshold)
	if err != nil {
		return 0, err
	}
	for _, problem := range problems {
		if problem.Confirmed && problem.Severity != "INFO" {
			roots["node:"+problem.NodeID] = struct{}{}
		}
	}
	return len(roots), nil
}

func (a *API) presentResources(items []domain.Component) {
	for index := range items {
		a.presentResource(&items[index])
	}
}

func genericResourceName(name, kind string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	switch kind {
	case "ssh":
		return name == "" || name == "ssh" || name == "server"
	case "postgres":
		return name == "" || name == "postgres" || name == "postgresql"
	default:
		return name == ""
	}
}

func resourceRuntimeIdentity(placement domain.ComponentPlacement) string {
	host := strings.TrimSpace(placement.EndpointHost)
	if host != "" && host != "localhost" && host != "::1" && !strings.HasPrefix(host, "127.") {
		return host
	}
	if placement.RuntimeRef == nil {
		return ""
	}
	value := strings.TrimSpace(*placement.RuntimeRef)
	if len(value) > 32 && !strings.ContainsAny(value, "-_/.") {
		return ""
	}
	return value
}

func hasResourceLocation(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func (a *API) listResources(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	items, err := product.ListResources(r.Context(), r.URL.Query().Get("q"), r.URL.Query().Get("business"), r.URL.Query().Get("type"), r.URL.Query().Get("unassigned") == "true")
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	items = resourceVisibility(items, r.URL.Query().Get("hidden") == "true", r.URL.Query().Get("include_hidden") == "true")
	a.presentResources(items)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func resourceVisibility(items []domain.Component, hiddenOnly, includeHidden bool) []domain.Component {
	if includeHidden {
		return items
	}
	filtered := make([]domain.Component, 0, len(items))
	for _, item := range items {
		if item.Hidden == hiddenOnly {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func (a *API) listBusinessResources(w http.ResponseWriter, r *http.Request) {
	business, err := a.store.GetBusinessBySlug(r.Context(), r.PathValue("slug"))
	if handleStoreError(w, err) {
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	items, err := product.ListResources(r.Context(), "", business.ID, "", false)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	items = resourceVisibility(items, false, false)
	a.presentResources(items)
	writeJSON(w, http.StatusOK, map[string]any{"business": business, "items": items})
}

func (a *API) getResource(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.GetResource(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&item)
	writeJSON(w, http.StatusOK, item)
}

func readResourceInput(w http.ResponseWriter, r *http.Request) (domain.ResourceInput, bool) {
	var input domain.ResourceInput
	if err := decodeJSON(w, r, &input); err != nil {
		return input, false
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Slug = strings.ToLower(strings.TrimSpace(input.Slug))
	if len(input.Name) < 1 || len(input.Name) > 100 || !validSlug(input.Slug) {
		writeError(w, http.StatusBadRequest, "invalid_resource", "resource name or slug is invalid")
		return input, false
	}
	seen := make(map[string]bool, len(input.BusinessIDs))
	for _, id := range input.BusinessIDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			writeError(w, http.StatusBadRequest, "invalid_businesses", "business ids must be non-empty and unique")
			return input, false
		}
		seen[id] = true
	}
	return input, true
}

func (a *API) updateResource(w http.ResponseWriter, r *http.Request) {
	input, ok := readResourceInput(w, r)
	if !ok {
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.UpdateResource(r.Context(), r.PathValue("id"), input)
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&item)
	writeJSON(w, http.StatusOK, item)
}

func (a *API) setResourceLabel(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Label *string `json:"display_label"`
	}
	if decodeJSON(w, r, &input) != nil {
		return
	}
	if input.Label == nil || utf8.RuneCountInString(strings.TrimSpace(*input.Label)) > 100 {
		writeError(w, 400, "invalid_label", "expected display label up to 100 characters")
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.SetResourceLabel(r.Context(), r.PathValue("id"), strings.TrimSpace(*input.Label))
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&item)
	writeJSON(w, 200, item)
}

func (a *API) setResourceFlags(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Favorite *bool `json:"favorite"`
		Hidden   *bool `json:"hidden"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	if input.Favorite == nil && input.Hidden == nil {
		writeError(w, http.StatusBadRequest, "invalid_flags", "favorite or hidden is required")
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.SetResourceFlags(r.Context(), r.PathValue("id"), input.Favorite, input.Hidden)
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&item)
	writeJSON(w, http.StatusOK, item)
}

func (a *API) setResourceBusiness(w http.ResponseWriter, r *http.Request) {
	var input struct {
		BusinessID string `json:"business_id"`
		Linked     *bool  `json:"linked"`
	}
	if decodeJSON(w, r, &input) != nil {
		return
	}
	if input.Linked == nil || input.BusinessID == "" {
		writeError(w, 400, "invalid_business", "business_id and linked are required")
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.SetResourceBusiness(r.Context(), r.PathValue("id"), input.BusinessID, *input.Linked)
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&item)
	writeJSON(w, http.StatusOK, item)
}

func (a *API) replaceResourceBusinesses(w http.ResponseWriter, r *http.Request) {
	var input struct {
		BusinessIDs []string `json:"business_ids"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	seen := make(map[string]bool, len(input.BusinessIDs))
	for _, id := range input.BusinessIDs {
		if id == "" || seen[id] {
			writeError(w, http.StatusBadRequest, "invalid_businesses", "business ids must be non-empty and unique")
			return
		}
		seen[id] = true
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	item, err := product.ReplaceResourceBusinesses(r.Context(), r.PathValue("id"), input.BusinessIDs)
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&item)
	writeJSON(w, http.StatusOK, item)
}

func (a *API) archiveResource(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	if handleStoreError(w, product.ArchiveResource(r.Context(), r.PathValue("id"))) {
		return
	}
	a.access.revokeResource(r.PathValue("id"))
	a.tunnels.CloseResource(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) getBusiness(w http.ResponseWriter, r *http.Request) {
	business, err := a.store.GetBusinessBySlug(r.Context(), r.PathValue("slug"))
	if handleStoreError(w, err) {
		return
	}
	product, ok := a.productStore(w)
	if !ok {
		return
	}
	components, err := product.ListBusinessComponents(r.Context(), business.ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	components = resourceVisibility(components, false, false)
	a.presentResources(components)
	writeJSON(w, http.StatusOK, map[string]any{"business": business, "components": components})
}

func (a *API) listBusinessComponents(w http.ResponseWriter, r *http.Request) {
	business, err := a.store.GetBusinessBySlug(r.Context(), r.PathValue("slug"))
	if handleStoreError(w, err) {
		return
	}
	product, ok := a.productStore(w)
	if !ok {
		return
	}
	components, err := product.ListBusinessComponents(r.Context(), business.ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	components = resourceVisibility(components, false, false)
	a.presentResources(components)
	writeJSON(w, http.StatusOK, map[string]any{"business": business, "items": components})
}

func (a *API) getComponent(w http.ResponseWriter, r *http.Request) {
	product, ok := a.productStore(w)
	if !ok {
		return
	}
	component, err := product.GetComponent(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	a.presentResource(&component)
	writeJSON(w, http.StatusOK, component)
}

func parseCapabilitySelector(selector string) (string, string, string, bool) {
	resource, capability, found := strings.Cut(strings.TrimSpace(selector), ":")
	if !found || capability == "" || strings.Contains(capability, ":") {
		return "", "", "", false
	}
	business, component := "", resource
	if strings.Contains(resource, "/") {
		var found bool
		business, component, found = strings.Cut(resource, "/")
		if !found || business == "" || component == "" || strings.Contains(component, "/") {
			return "", "", "", false
		}
	}
	if component == "" {
		return "", "", "", false
	}
	if capability != domain.ServiceTypeSSH && capability != "postgres" && capability != "tcp" {
		return "", "", "", false
	}
	return business, component, capability, true
}

func (a *API) businessConnectPlan(w http.ResponseWriter, r *http.Request) {
	a.resolveBusinessConnect(w, r, r.PathValue("business"), r.PathValue("component"), r.PathValue("capability"))
}

func (a *API) cliBusinessConnectPlan(w http.ResponseWriter, r *http.Request) {
	business, component, capability, ok := parseCapabilitySelector(r.URL.Query().Get("selector"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_selector", "selector must be <resource>:<action> or <business>/<resource>:<action>")
		return
	}
	a.resolveResourceConnect(w, r, business, component, capability)
}

func (a *API) resolveBusinessConnect(w http.ResponseWriter, r *http.Request, business, component, capability string) {
	a.resolveResourceConnect(w, r, business, component, capability)
}

func (a *API) resourceConnectPlan(w http.ResponseWriter, r *http.Request) {
	a.resolveResourceConnect(w, r, r.PathValue("business"), r.PathValue("resource"), r.PathValue("action"))
}

func (a *API) resolveResourceConnect(w http.ResponseWriter, r *http.Request, business, resource, capability string) {
	if capability != domain.ServiceTypeSSH && capability != "postgres" && capability != "tcp" {
		writeError(w, http.StatusBadRequest, "invalid_action", "action must be ssh, postgres or tcp")
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	resolution, err := product.ResolveResourceCapability(r.Context(), business, resource, capability)
	if handleStoreError(w, err) {
		return
	}
	placement, err := chooseConnectPlacement(resolution.Component.Placements, r.URL.Query().Get("node_id"), r.URL.Query().Get("placement_id"))
	if errors.Is(err, store.ErrPlacementConflict) {
		writeError(w, http.StatusConflict, "ambiguous_placement", "select a Node or Placement for this Resource")
		return
	}
	if handleStoreError(w, err) {
		return
	}
	resolution.Placement = placement
	if !a.tunnels.AgentOnline(resolution.Placement.NodeID) {
		writeError(w, http.StatusConflict, "agent_offline", "the Noderivo Agent for this Placement is not connected")
		return
	}
	// The Placement owns the safe transport endpoint. A Resource capability may
	// have several runtime Placements and is not itself a host/port selector.
	service, err := a.store.GetService(r.Context(), resolution.Placement.LegacyServiceID)
	if handleStoreError(w, err) {
		return
	}
	if service.NodeID != resolution.Placement.NodeID || service.Type != capability {
		writeError(w, http.StatusConflict, "placement_changed", "the selected Placement no longer matches this Resource")
		return
	}
	policyLevel, ok := a.servicePolicy(w, r, service.ID)
	if !ok {
		return
	}
	if !a.validateDockerTunnelTarget(w, r, service) {
		return
	}
	targetHost, targetPort := resolution.Placement.EndpointHost, resolution.Placement.EndpointPort
	if capability == domain.ServiceTypeSSH {
		targetHost, targetPort = domain.SSHServiceHost, domain.SSHServicePort
	}
	scheme := capability
	if scheme == "postgres" {
		scheme = "postgresql"
	}
	response := map[string]any{
		"component":     resolution.Component,
		"access_policy": policyLevel,
		"capability":    resolution.Capability, "placement": resolution.Placement,
		"service_id": service.ID, "transport": map[string]any{"type": "relay"},
		"target": map[string]any{"host": targetHost, "port": targetPort},
		"client": map[string]any{"scheme": scheme},
	}
	presentedComponent := resolution.Component
	a.presentResource(&presentedComponent)
	response["component"] = presentedComponent
	if resolution.Business.ID != "" {
		response["business"] = resolution.Business
	}
	writeJSON(w, http.StatusOK, response)
}

func chooseConnectPlacement(placements []domain.ComponentPlacement, nodeID, placementID string) (domain.ComponentPlacement, error) {
	var selected domain.ComponentPlacement
	count := 0
	for _, placement := range placements {
		if placement.Status != "RUNNING" && placement.Status != "UNKNOWN" {
			continue
		}
		if nodeID != "" && placement.NodeID != nodeID || placementID != "" && placement.ID != placementID {
			continue
		}
		selected = placement
		count++
	}
	if count == 0 {
		return domain.ComponentPlacement{}, store.ErrNotFound
	}
	if count > 1 {
		return domain.ComponentPlacement{}, store.ErrPlacementConflict
	}
	return selected, nil
}

func (a *API) cliBusinesses(w http.ResponseWriter, r *http.Request) {
	product, ok := a.productStore(w)
	if !ok {
		return
	}
	items, err := product.ListBusinessSummaries(r.Context())
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.presentBusinessSummaries(r.Context(), items); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) cliResources(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	items, err := product.ListResources(r.Context(), "", r.URL.Query().Get("business"), "", false)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	items = resourceVisibility(items, false, false)
	a.presentResources(items)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) cliBusinessComponents(w http.ResponseWriter, r *http.Request) {
	business, err := a.store.GetBusinessBySlug(r.Context(), r.PathValue("business"))
	if handleStoreError(w, err) {
		return
	}
	product, ok := a.productStore(w)
	if !ok {
		return
	}
	items, err := product.ListBusinessComponents(r.Context(), business.ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	items = resourceVisibility(items, false, false)
	a.presentResources(items)
	writeJSON(w, http.StatusOK, map[string]any{"business": business, "items": items})
}

func (a *API) createBusiness(w http.ResponseWriter, r *http.Request) {
	var input domain.BusinessInput
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.Slug = strings.ToLower(strings.TrimSpace(input.Slug))
	input.Name = strings.TrimSpace(input.Name)
	if !validSlug(input.Slug) || len(input.Name) < 1 || len(input.Name) > 100 || !cleanOptional(&input.Description, 500) {
		writeError(w, http.StatusBadRequest, "invalid_business", "business slug, name or description is invalid")
		return
	}
	business, err := a.store.CreateBusiness(r.Context(), input)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, business)
}

func (a *API) updateBusiness(w http.ResponseWriter, r *http.Request) {
	var input domain.BusinessInput
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.Slug = strings.ToLower(strings.TrimSpace(input.Slug))
	input.Name = strings.TrimSpace(input.Name)
	if !validSlug(input.Slug) || len(input.Name) < 1 || len(input.Name) > 100 || !cleanOptional(&input.Description, 500) {
		writeError(w, http.StatusBadRequest, "invalid_business", "business slug, name or description is invalid")
		return
	}
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	business, err := product.UpdateBusiness(r.Context(), r.PathValue("slug"), input)
	if handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, business)
}

func (a *API) deleteBusiness(w http.ResponseWriter, r *http.Request) {
	product, ok := a.usabilityStore(w)
	if !ok {
		return
	}
	if handleStoreError(w, product.DeleteBusiness(r.Context(), r.PathValue("slug"))) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) cliDevices(w http.ResponseWriter, r *http.Request) {
	nodes, err := a.store.ListNodes(r.Context(), 10_000, 0)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	items := make([]map[string]string, 0, len(nodes))
	for i := range nodes {
		a.setNodeStatus(&nodes[i])
		items = append(items, map[string]string{"id": nodes[i].ID, "name": nodes[i].Name, "status": strings.ToLower(nodes[i].Status)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) createTunnelAudit(w http.ResponseWriter, r *http.Request) {
	var input domain.TunnelAuditInput
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	service, err := a.store.GetService(r.Context(), input.ServiceID)
	if handleStoreError(w, err) {
		return
	}
	if !a.allowStandardCLIService(w, r, service.ID) {
		return
	}
	if !a.validateDockerTunnelTarget(w, r, service) {
		return
	}
	expectedTransport := "ssh"
	if service.EndpointType == "docker" {
		expectedTransport = "ssh-agent"
	}
	if input.Transport != expectedTransport || input.LocalHost != "127.0.0.1" || input.LocalPort < 1 || input.LocalPort > 65535 || input.TargetHost != service.EndpointHost || input.TargetPort != service.EndpointPort || len(input.ClientVersion) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_tunnel", "tunnel endpoints do not match the service connection plan")
		return
	}
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	auditID, err := a.store.CreateTunnelAudit(r.Context(), token.ID, currentUser(r).Username, input)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": auditID, "status": "CREATED"})
}

func validContainerID(value string) bool {
	if len(value) < 12 || len(value) > 128 || len(value)%2 != 0 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (a *API) updateTunnelAudit(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Status string  `json:"status"`
		Result *string `json:"result"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.Status = strings.ToUpper(strings.TrimSpace(input.Status))
	valid := map[string]bool{"CONNECTING": true, "ACTIVE": true, "CLOSED": true, "FAILED": true, "LOST": true}
	terminal := input.Status == "CLOSED" || input.Status == "FAILED" || input.Status == "LOST"
	if !valid[input.Status] || (input.Result != nil && len(*input.Result) > 500) || (terminal && (input.Result == nil || strings.TrimSpace(*input.Result) == "")) {
		writeError(w, http.StatusBadRequest, "invalid_status", "invalid tunnel lifecycle status")
		return
	}
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	if handleStoreError(w, a.store.UpdateTunnelAudit(r.Context(), r.PathValue("id"), token.ID, input.Status, input.Result)) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) getNode(w http.ResponseWriter, r *http.Request) {
	node, err := a.store.GetNode(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	if err := a.enrichNode(r.Context(), &node); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (a *API) getNodeImpact(w http.ResponseWriter, r *http.Request) {
	node, err := a.store.GetNode(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	if err := a.enrichNode(r.Context(), &node); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, node.Impact)
}

func (a *API) getNodeEvents(w http.ResponseWriter, r *http.Request) {
	limit := boundedInt(r.URL.Query().Get("limit"), 50, 1, 200)
	events, err := a.store.ListNodeEvents(r.Context(), r.PathValue("id"), limit)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

// Older Linux agents report distribution names or no OS. Intel Macs
// share the architecture but cannot run the systemd updater.
func managedUpgradePlatform(node domain.Node) bool {
	if node.OS != nil && (strings.EqualFold(*node.OS, "macOS") || strings.EqualFold(*node.OS, "darwin")) {
		return false
	}
	return node.Architecture != nil && (*node.Architecture == "amd64" || *node.Architecture == "x86_64")
}

func (a *API) upgradeNodeAgent(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("id")
	node, err := a.store.GetNode(r.Context(), nodeID)
	if handleStoreError(w, err) {
		return
	}
	if !a.tunnels.AgentOnline(nodeID) {
		writeError(w, http.StatusConflict, "agent_control_offline", "Agent control connection is offline; reinstall the current Agent once to enable managed upgrades")
		return
	}
	if !managedUpgradePlatform(node) {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_architecture", "managed Agent upgrades currently support Linux amd64")
		return
	}
	if node.AgentVersion != nil && *node.AgentVersion == a.agentReleaseVersion {
		writeError(w, http.StatusConflict, "already_current", "Agent is already running the current release")
		return
	}
	if node.AgentUpgradeStatus != nil && (*node.AgentUpgradeStatus == "REQUESTED" || *node.AgentUpgradeStatus == "ACCEPTED" || *node.AgentUpgradeStatus == "DOWNLOADING" || *node.AgentUpgradeStatus == "INSTALLING") {
		writeError(w, http.StatusConflict, "upgrade_in_progress", "an Agent upgrade is already in progress")
		return
	}
	if err := a.store.RequestAgentUpgrade(r.Context(), nodeID, a.agentReleaseVersion); err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.tunnels.UpgradeAgent(nodeID, a.agentReleaseVersion); err != nil {
		_ = a.store.UpdateAgentUpgrade(r.Context(), nodeID, a.agentReleaseVersion, "FAILED", "control_send_failed")
		writeError(w, http.StatusConflict, "control_send_failed", "Agent upgrade command could not be delivered")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"target_version": a.agentReleaseVersion, "status": "REQUESTED"})
}

func (a *API) refreshNodeReport(w http.ResponseWriter, r *http.Request) {
	nodeID := r.PathValue("id")
	if _, err := a.store.GetNode(r.Context(), nodeID); handleStoreError(w, err) {
		return
	}
	if !a.tunnels.AgentOnline(nodeID) {
		writeError(w, http.StatusConflict, "agent_control_offline", "Agent control connection is offline")
		return
	}
	a.refreshMu.Lock()
	if a.refreshingNodes[nodeID] {
		a.refreshMu.Unlock()
		writeError(w, http.StatusConflict, "refresh_in_progress", "a collection is already in progress")
		return
	}
	if a.refreshingNodes == nil {
		a.refreshingNodes = make(map[string]bool)
	}
	a.refreshingNodes[nodeID] = true
	a.refreshMu.Unlock()
	defer func() {
		a.refreshMu.Lock()
		delete(a.refreshingNodes, nodeID)
		a.refreshMu.Unlock()
	}()
	response, err := a.tunnels.Request(nodeID, protocol.ControlMessage{Type: protocol.ControlRefreshReport, ProtocolVersion: protocol.Version}, 50*time.Second)
	if err != nil {
		code := "report_failed"
		status := http.StatusBadGateway
		if errors.Is(err, serverTunnel.ErrAgentOffline) {
			code, status = "agent_control_offline", http.StatusConflict
		}
		if errors.Is(err, context.DeadlineExceeded) {
			code, status = "refresh_timeout", http.StatusGatewayTimeout
		}
		if response.ErrorCode == "refresh_unsupported" {
			code, status = "refresh_unsupported", http.StatusConflict
		}
		writeError(w, status, code, "Agent could not complete a fresh report")
		return
	}
	if response.Type != protocol.ControlRefreshResult || response.SentAt.IsZero() {
		writeError(w, http.StatusBadGateway, "invalid_refresh_result", "Agent returned an invalid collection result")
		return
	}
	writeJSON(w, http.StatusOK, map[string]time.Time{"sampled_at": response.SentAt})
}

func (a *API) getNodeMetrics(w http.ResponseWriter, r *http.Request) {
	metrics, err := a.store.GetNodeMetrics(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	metrics.Stale = time.Since(metrics.ReceivedAt) > a.dataStaleThreshold
	writeJSON(w, http.StatusOK, metrics)
}

func (a *API) getNodeWorkloads(w http.ResponseWriter, r *http.Request) {
	projects, err := a.store.ListNodeComposeProjects(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	for i := range projects {
		projects[i].Stale = time.Since(projects[i].LastSeenAt) > a.dataStaleThreshold
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": projects})
}

func (a *API) getNodeContainers(w http.ResponseWriter, r *http.Request) {
	limit := boundedInt(r.URL.Query().Get("limit"), 100, 1, 200)
	offset := boundedInt(r.URL.Query().Get("offset"), 0, 0, 1_000_000)
	containers, err := a.store.ListNodeContainers(r.Context(), r.PathValue("id"), limit, offset)
	if handleStoreError(w, err) {
		return
	}
	for i := range containers {
		containers[i].Stale = time.Since(containers[i].LastSeenAt) > a.dataStaleThreshold
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": containers, "limit": limit, "offset": offset})
}

func (a *API) getContainer(w http.ResponseWriter, r *http.Request) {
	container, err := a.store.GetContainer(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	container.Stale = time.Since(container.LastSeenAt) > a.dataStaleThreshold
	writeJSON(w, http.StatusOK, container)
}

type nodeIDKey struct{}

type cliTokenKey struct{}
type cliAuthenticatedAtKey struct{}

func (a *API) cliAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authStartedAt := time.Now()
		parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) < 32 {
			writeError(w, http.StatusUnauthorized, "invalid_token", "valid CLI token required")
			return
		}
		token, err := a.store.AuthenticateCLIToken(r.Context(), digest(parts[1]))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_token", "valid CLI token required")
			return
		}
		workspaceID := token.User.WorkspaceID
		if selected := r.Header.Get("X-Noderivo-Workspace"); selected != "" && r.URL.Path != "/api/v1/cli/workspaces" {
			if !resourceIDPattern.MatchString(selected) {
				writeError(w, 400, "invalid_workspace", "invalid Workspace ID")
				return
			}
			membership, ok := a.store.(store.WorkspaceMembershipStore)
			if !ok {
				writeError(w, 503, "workspace_unavailable", "Workspace membership unavailable")
				return
			}
			items, err := membership.ListAccessibleWorkspaces(r.Context(), token.User.ID)
			if err != nil {
				a.internalError(w, r, err)
				return
			}
			found := false
			for _, item := range items {
				if item.ID == selected {
					workspaceID = selected
					token.User.WorkspaceRole = item.Role
					found = true
					break
				}
			}
			if !found {
				writeError(w, 403, "workspace_forbidden", "Workspace membership required")
				return
			}
		}
		if workspaceID == "" && r.URL.Path != "/api/v1/cli/workspaces" && r.URL.Path != "/api/v1/cli/whoami" && r.URL.Path != "/api/v1/cli/token" {
			writeError(w, 403, "workspace_required", "请先加入一个工作空间")
			return
		}
		token.User.WorkspaceID = workspaceID
		ctx := store.WithWorkspace(r.Context(), workspaceID)
		ctx = context.WithValue(ctx, cliTokenKey{}, token)
		ctx = context.WithValue(ctx, cliAuthenticatedAtKey{}, authStartedAt)
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, userKey{}, token.User)))
	})
}

func (a *API) cliWhoami(w http.ResponseWriter, r *http.Request) {
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	writeJSON(w, http.StatusOK, map[string]any{"username": token.User.Username, "role": token.User.Role, "token_name": token.Name, "expires_at": token.ExpiresAt})
}

func (a *API) cliLogout(w http.ResponseWriter, r *http.Request) {
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	if handleStoreError(w, a.store.RevokeCLIToken(r.Context(), token.ID)) {
		return
	}
	a.tunnels.CloseToken(token.ID, "cli_logout")
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) createTunnelSession(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ServiceID       string `json:"service_id"`
		LocalPort       int    `json:"local_port"`
		ClientVersion   string `json:"client_version"`
		GrantID         string `json:"grant_id"`
		GrantSecret     string `json:"grant_secret"`
		DeviceNonce     string `json:"device_nonce"`
		DeviceSignature string `json:"device_signature"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	input.ServiceID = strings.TrimSpace(input.ServiceID)
	if input.ServiceID == "" || input.LocalPort < 1 || input.LocalPort > 65535 || len(input.ClientVersion) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_tunnel", "service_id and local port are required")
		return
	}
	service, err := a.store.GetService(r.Context(), input.ServiceID)
	if handleStoreError(w, err) {
		return
	}
	level, ok := a.servicePolicy(w, r, service.ID)
	if !ok {
		return
	}
	var grant store.CLIAccessGrant
	if level != "standard" {
		var valid bool
		grant, valid = a.verifyCLIGrant(w, r, service.ID, cliGrantProof{GrantID: input.GrantID, Secret: input.GrantSecret, Nonce: input.DeviceNonce, Signature: input.DeviceSignature})
		if !valid {
			return
		}
		if grant.PolicyLevel != level {
			writeError(w, 403, "grant_policy_changed", "Resource policy changed")
			return
		}
	} else if input.GrantID != "" || input.GrantSecret != "" {
		writeError(w, 400, "invalid_grant", "Grant not needed for Standard Resource")
		return
	}
	if !a.tunnels.AgentOnline(service.NodeID) {
		writeError(w, http.StatusConflict, "agent_offline", "the Noderivo Agent is not connected")
		return
	}
	endpoint, err := a.relayEndpoint(service, "")
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_endpoint", err.Error())
		return
	}
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	targetHost, targetPort := service.EndpointHost, service.EndpointPort
	if service.Type == domain.ServiceTypeSSH {
		targetHost, targetPort = domain.SSHServiceHost, domain.SSHServicePort
	}
	auditInput := domain.TunnelAuditInput{ServiceID: service.ID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: input.LocalPort, TargetHost: targetHost, TargetPort: targetPort, ClientVersion: input.ClientVersion}
	auditID, err := a.store.CreateTunnelAudit(r.Context(), token.ID, currentUser(r).Username, auditInput)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.store.UpdateTunnelAudit(r.Context(), auditID, token.ID, "CONNECTING", nil); err != nil {
		a.internalError(w, r, err)
		return
	}
	grantUntil := time.Now().Add(8 * time.Hour)
	if level != "standard" {
		grantUntil = grant.ExpiresAt
	}
	selected, err := a.nodeGateway(r.Context(), currentUser(r).WorkspaceID, service.NodeID)
	var dest *serverTunnel.Gateway
	var choice string
	if err == nil {
		dest, choice, err = a.agentGateway(r.Context(), currentUser(r).WorkspaceID, service.NodeID, selected)
	}
	if err == nil {
		selected, err = a.gatewayByID(currentUser(r).WorkspaceID, selected, r.Header.Get("X-Noderivo-Gateway"), false)
	}
	op := "tcp"
	if service.Type == domain.ServiceTypeSSH {
		op = "ssh"
	}
	if err != nil {
		reason := "gateway_unavailable"
		_ = a.store.UpdateTunnelAudit(r.Context(), auditID, token.ID, "FAILED", &reason)
		writeError(w, 503, reason, "selected gateway unavailable")
		return
	}
	created, err := a.tunnels.Create(serverTunnel.CreateInput{WorkspaceID: currentUser(r).WorkspaceID, Gateway: dest,
		Ingress: selected, Operation: op, AgentChoice: choice,
		StreamFIN: r.Header.Get("X-Noderivo-Stream") == "fin/1",
		NodeID:    service.NodeID, ServiceID: service.ID,
		AuditID:         auditID,
		TokenID:         token.ID,
		UserID:          currentUser(r).ID,
		RelayURL:        "/api/tunnels/relay",
		Endpoint:        endpoint,
		AuthenticatedAt: r.Context().Value(cliAuthenticatedAtKey{}).(time.Time),
		GrantID:         grant.ID, ConsoleHash: grant.ConsoleHash,
		GrantUntil: grantUntil, Setup: r.Context(),
	})
	if err != nil {
		result := "agent_offline"
		status := http.StatusConflict
		message := "the Agent could not start the tunnel"
		if errors.Is(err, serverTunnel.ErrOfficialQuota) {
			result = "official_workspace_quota"
			status = 429
			message = "当前空间已达到官方网关会话额度"
		} else if errors.Is(err, serverTunnel.ErrUserRevoked) {
			result = "authorization_revoked"
			status = http.StatusUnauthorized
			message = "the account authorization was revoked"
		} else if !errors.Is(err, serverTunnel.ErrAgentOffline) {
			result = "control_send_failed"
			if selected != nil {
				result = "gateway_unavailable"
				status = http.StatusServiceUnavailable
				message = "assigned gateway unavailable"
			}
		}
		_ = a.store.UpdateTunnelAudit(r.Context(), auditID, token.ID, "FAILED", &result)
		writeError(w, status, result, message)
		return
	}
	if grant.ID != "" {
		go a.watchCLIGrant(grant.ID, created.SessionID, token.ID)
	}
	origin := ""
	if selected != nil {
		origin = selected.Origin
	}
	writeJSON(w, http.StatusCreated, map[string]any{"gateway_origin": origin, "stream_fin": created.StreamFIN, "session_id": created.SessionID, "relay_url": "/api/tunnels/relay", "ticket": created.CLITicket, "expires_in": int(time.Until(created.ExpiresAt).Seconds())})
}

func (a *API) validateDockerTunnelTarget(w http.ResponseWriter, r *http.Request, service domain.Service) bool {
	err := a.store.ValidateDockerTunnelTarget(r.Context(), service)
	if err == nil {
		return true
	}
	if errors.Is(err, store.ErrEndpointUnsupported) {
		writeError(w, http.StatusUnprocessableEntity, "unsupported_container_network", "this container network or loopback-only listener is not reachable by the Agent; publish the port on host loopback or use a bridge-network listener")
		return false
	}
	if errors.Is(err, store.ErrNotFound) {
		if service.Source == "host" {
			writeError(w, http.StatusConflict, "host_listener_unavailable", "the host listener evidence is stale or its Agent does not support socket identity")
		} else {
			writeError(w, http.StatusConflict, "container_not_running", "the discovered container is no longer running")
		}
		return false
	}
	a.internalError(w, r, err)
	return false
}

func relayEndpoint(service domain.Service) (protocol.ServiceEndpoint, error) {
	if service.Type == domain.ServiceTypeSSH {
		return protocol.ServiceEndpoint{Type: "tcp", Host: domain.SSHServiceHost, Port: domain.SSHServicePort}, nil
	}
	switch service.EndpointType {
	case "docker":
		if service.RuntimeType != "docker" || service.RuntimeRef == nil || !validContainerID(*service.RuntimeRef) {
			return protocol.ServiceEndpoint{}, errors.New("the Docker service has no usable container ID")
		}
		port := service.EndpointPort
		if service.InternalPort != nil {
			port = *service.InternalPort
		}
		return protocol.ServiceEndpoint{Type: "docker", ContainerID: *service.RuntimeRef, Port: port}, nil
	case "host":
		ip := net.ParseIP(service.EndpointHost)
		if ip == nil || !ip.IsLoopback() {
			return protocol.ServiceEndpoint{}, errors.New("TCP endpoints must use a loopback address")
		}
		endpoint := protocol.ServiceEndpoint{Type: "tcp", Host: service.EndpointHost, Port: service.EndpointPort}
		if service.RuntimeRef != nil {
			if service.Source == "host" && strings.HasPrefix(*service.RuntimeRef, "socket:") {
				endpoint.HostSocketInode = strings.TrimPrefix(*service.RuntimeRef, "socket:")
			} else {
				endpoint.RuntimeRef = *service.RuntimeRef
			}
		}
		return endpoint, nil
	default:
		return protocol.ServiceEndpoint{}, errors.New("unsupported service endpoint")
	}
}

func (a *API) getTunnelSession(w http.ResponseWriter, r *http.Request) {
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	status, err := a.tunnels.Get(r.PathValue("id"), token.ID)
	if errors.Is(err, serverTunnel.ErrSessionAbsent) {
		writeError(w, http.StatusNotFound, "session_not_found", "tunnel session not found")
		return
	}
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (a *API) agentControl(w http.ResponseWriter, r *http.Request) {
	nodeID := r.Context().Value(nodeIDKey{}).(string)
	if a.gateways != nil && r.Header.Get("X-Noderivo-Control") != protocol.GatewayProtocol {
		writeError(w, 426, "agent_upgrade_required", "gateway-capable Agent required")
		return
	}
	if id := r.Header.Get("X-Noderivo-Gateway"); id != "" {
		allowed := false
		list, err := a.agentChoices(r)
		for _, g := range list {
			if g.ID == id {
				allowed = true
			}
		}
		if err != nil || !allowed {
			writeError(w, 403, "gateway_unavailable", "gateway outside assignment")
			return
		}
	}
	observedAddress := a.clientIPs.Resolve(r)
	if observedAddress == "" {
		writeError(w, http.StatusBadRequest, "invalid_source_address", "unable to determine Agent source address")
		return
	}
	connection, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	if err := a.store.ObserveNodeSource(r.Context(), nodeID, observedAddress, time.Now().UTC()); err != nil {
		a.logger.Warn("observe Agent source", "node_id", nodeID, "error", err)
		_ = connection.Close(websocket.StatusInternalError, "source observation failed")
		return
	}
	connection.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer connection.Close(websocket.StatusNormalClosure, "control closed")
	var writeMu sync.Mutex
	send := func(message protocol.ControlMessage) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		writeCtx, writeCancel := context.WithTimeout(ctx, 10*time.Second)
		defer writeCancel()
		return wsjson.Write(writeCtx, connection, message)
	}
	info := serverTunnel.SelectionInfo{}
	switch reason := r.Header.Get("X-Noderivo-Selection"); reason {
	case "stable", "lowest_cost", "manual_order":
		if ms, e := strconv.Atoi(r.Header.Get("X-Noderivo-Probe-Ms")); e == nil && ms >= 0 && ms <= 2500 && r.Header.Get("X-Noderivo-Gateway") != "" {
			info = serverTunnel.SelectionInfo{Reason: reason, ProbeMS: ms}
		}
	}
	unregister := a.tunnels.RegisterSelectedRoute(nodeID, r.Header.Get("X-Noderivo-Gateway"), info, r.Header.Get("X-Noderivo-Stream") == "fin/1", send, func() { _ = connection.Close(websocket.StatusPolicyViolation, "replaced") })
	defer unregister()
	for {
		var message protocol.ControlMessage
		if err := wsjson.Read(ctx, connection, &message); err != nil {
			return
		}
		if message.ProtocolVersion != protocol.Version {
			_ = connection.Close(websocket.StatusPolicyViolation, "unsupported protocol")
			return
		}
		switch message.Type {
		case protocol.ControlHeartbeat:
			if message.AgentVersion == "" || len(message.AgentVersion) > 100 {
				_ = connection.Close(websocket.StatusPolicyViolation, "invalid Agent version")
				return
			}
			if caps, ok := a.store.(interface {
				SetGatewayCapability(context.Context, string, bool) error
			}); ok {
				if err := caps.SetGatewayCapability(ctx, nodeID, r.Header.Get("X-Noderivo-Control") == protocol.GatewayProtocol); err != nil {
					return
				}
			}
			if err := a.store.TouchNode(ctx, nodeID, message.AgentVersion); err != nil {
				a.logger.Warn("control heartbeat", "node_id", nodeID, "error", err)
			}
		case protocol.ControlInventory:
			if message.AgentVersion == "" || len(message.AgentVersion) > 100 || message.Inventory == nil || !validInventory(*message.Inventory) {
				_ = connection.Close(websocket.StatusPolicyViolation, "invalid inventory")
				return
			}
			if err := a.store.ApplyInventory(ctx, nodeID, message.AgentVersion, *message.Inventory, time.Now().UTC()); err != nil {
				a.logger.Warn("apply Agent inventory", "node_id", nodeID, "error", err)
			}
		case protocol.ControlTunnelFailed:
			a.tunnels.Fail(nodeID, message.SessionID, message.ErrorCode)
		case protocol.ControlUpgradeStatus:
			valid := map[string]bool{"ACCEPTED": true, "DOWNLOADING": true, "INSTALLING": true, "SUCCEEDED": true, "FAILED": true}
			if !valid[message.UpgradeStatus] || message.TargetVersion == "" || len(message.ErrorCode) > 100 {
				continue
			}
			if err := a.store.UpdateAgentUpgrade(ctx, nodeID, message.TargetVersion, message.UpgradeStatus, message.ErrorCode); err != nil && !errors.Is(err, store.ErrNotFound) {
				a.logger.Warn("update Agent upgrade status", "node_id", nodeID, "error", err)
			}
		case protocol.ControlServiceResult:
			a.tunnels.ResolveRequest(message)
		}
	}
}

func validInventory(inventory protocol.Inventory) bool {
	if !validInventoryText(inventory.Hostname, 255, false) || !validInventoryText(inventory.MachineID, 128, true) || !validInventoryText(inventory.OS, 200, false) || !validInventoryText(inventory.OSVersion, 200, true) || !validInventoryText(inventory.Architecture, 50, false) || inventory.CPUCores < 1 || inventory.CPUCores > 4096 || inventory.MemoryTotal < 0 || len(inventory.Interfaces) > 256 {
		return false
	}
	seenInterfaces := map[string]bool{}
	knownAddresses := map[string]bool{}
	totalAddresses := 0
	for _, item := range inventory.Interfaces {
		if !validInventoryText(item.Name, 128, false) || (item.State != "" && item.State != "up" && item.State != "down") || len(item.Addresses) > 256 || seenInterfaces[item.Name] {
			return false
		}
		seenInterfaces[item.Name] = true
		for _, address := range item.Addresses {
			totalAddresses++
			ip := net.ParseIP(address.Address)
			if ip == nil || (address.Family != "ipv4" && address.Family != "ipv6") || (address.Family == "ipv4" && (ip.To4() == nil || address.Prefix < 0 || address.Prefix > 32)) || (address.Family == "ipv6" && (ip.To4() != nil || address.Prefix < 0 || address.Prefix > 128)) {
				return false
			}
			knownAddresses[ip.String()] = true
		}
	}
	if totalAddresses > 2048 {
		return false
	}
	if inventory.PrimaryLocalAddress != nil {
		ip := net.ParseIP(inventory.PrimaryLocalAddress.Address)
		if ip == nil || ip.IsLoopback() || !knownAddresses[ip.String()] {
			return false
		}
	}
	return true
}

func validInventoryText(value string, limit int, allowEmpty bool) bool {
	if (!allowEmpty && value == "") || len(value) > limit || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	return true
}

func (a *API) tunnelRelay(w http.ResponseWriter, r *http.Request) {
	ticket := bearerToken(r.Header.Get("Authorization"))
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if len(ticket) < 32 || !strings.HasPrefix(sessionID, "ts_") {
		writeError(w, http.StatusUnauthorized, "invalid_ticket", "valid tunnel ticket required")
		return
	}
	connection, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	connection.SetReadLimit(1 << 20)
	stream := relayWebSocketConn{Conn: websocket.NetConn(r.Context(), connection, websocket.MessageBinary)}
	done, err := a.tunnels.Attach(sessionID, ticket, stream)
	if err != nil {
		_ = connection.Close(websocket.StatusPolicyViolation, "invalid ticket")
		return
	}
	<-done
	_ = connection.Close(websocket.StatusNormalClosure, "tunnel closed")
}

// relayWebSocketConn presents a normal WebSocket close as stream EOF. This
// keeps the transport-specific close handshake out of the Tunnel manager and
// prevents an ordinary database client disconnect from being audited as a
// relay failure.
type relayWebSocketConn struct {
	net.Conn
}

func (c relayWebSocketConn) Read(buffer []byte) (int, error) {
	n, err := c.Conn.Read(buffer)
	return n, normalizeRelayWebSocketError(err)
}

func (c relayWebSocketConn) Write(buffer []byte) (int, error) {
	n, err := c.Conn.Write(buffer)
	return n, normalizeRelayWebSocketError(err)
}

func normalizeRelayWebSocketError(err error) error {
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return io.EOF
	default:
		return err
	}
}

func bearerToken(header string) string {
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

func (a *API) agentAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || len(parts[1]) < 32 {
			writeError(w, http.StatusUnauthorized, "invalid_token", "valid node token required")
			return
		}
		nodeID, err := a.store.AuthenticateNodeToken(r.Context(), digest(parts[1]))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_token", "valid node token required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nodeIDKey{}, nodeID)))
	})
}

func (a *API) heartbeat(w http.ResponseWriter, r *http.Request) {
	var input protocol.Heartbeat
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	if input.ProtocolVersion != protocol.Version || input.AgentVersion == "" || input.SentAt.IsZero() {
		writeError(w, http.StatusBadRequest, "invalid_heartbeat", "unsupported or incomplete heartbeat")
		return
	}
	if err := a.store.TouchNode(r.Context(), r.Context().Value(nodeIDKey{}).(string), input.AgentVersion); err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.store.ReconcileProblems(r.Context(), a.offlineThreshold, a.dataStaleThreshold); err != nil {
		a.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) report(w http.ResponseWriter, r *http.Request) {
	var input protocol.Report
	if err := decodeJSONLimit(w, r, &input, 4<<20); err != nil {
		return
	}
	if input.ProtocolVersion != protocol.Version || len(input.ReportID) < 20 || len(input.ReportID) > 200 || input.AgentVersion == "" || len(input.AgentVersion) > 100 || input.SampledAt.IsZero() || input.SampledAt.After(time.Now().Add(10*time.Minute)) || !validDockerModule(input.Docker) || !validServicesModule(input.Services) {
		writeError(w, http.StatusBadRequest, "invalid_report", "unsupported or incomplete report")
		return
	}
	accepted, err := a.store.ApplyReport(r.Context(), r.Context().Value(nodeIDKey{}).(string), input)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.store.ReconcileProblems(r.Context(), a.offlineThreshold, a.dataStaleThreshold); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"accepted": accepted})
}

func validServicesModule(module protocol.ServicesModule) bool {
	if !module.Success {
		return module.Data == nil && !module.Complete && len(module.ErrorCode) <= 100
	}
	if module.Data == nil || !module.Complete || len(module.Data.Items) > 2000 {
		return false
	}
	seen := make(map[string]bool, len(module.Data.Items))
	for _, service := range module.Data.Items {
		if len(service.Name) < 1 || len(service.Name) > 255 || len(service.State) < 1 || len(service.State) > 50 || seen[service.Name] {
			return false
		}
		seen[service.Name] = true
	}
	if len(module.Data.HostTCP) > 256 || (!module.Data.HostTCPComplete && len(module.Data.HostTCP) > 0) {
		return false
	}
	for _, listener := range module.Data.HostTCP {
		ip := net.ParseIP(listener.Address)
		if listener.Port < 1 || listener.Port > 65535 || ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified()) || len(listener.Inode) < 1 || len(listener.Inode) > 20 {
			return false
		}
		if _, err := strconv.ParseUint(listener.Inode, 10, 64); err != nil {
			return false
		}
	}
	return true
}

func validDockerModule(module protocol.DockerModule) bool {
	if !module.Success {
		return module.Data == nil && !module.Complete && len(module.ErrorCode) <= 100
	}
	if module.Data == nil || len(module.Data.Containers) > 2000 || len(module.Data.SwarmServices) > 2000 || (!module.Data.SwarmComplete && len(module.Data.SwarmServices) > 0) {
		return false
	}
	serviceIDs := make(map[string]bool, len(module.Data.SwarmServices))
	for _, service := range module.Data.SwarmServices {
		if len(service.ID) < 12 || len(service.ID) > 64 || len(service.Name) == 0 || len(service.Name) > 255 || service.Desired < 0 || service.Desired > 100000 || service.Running < 0 || service.Running > 100000 || serviceIDs[service.ID] {
			return false
		}
		serviceIDs[service.ID] = true
	}
	seen := make(map[string]struct{}, len(module.Data.Containers))
	for _, c := range module.Data.Containers {
		if len(c.ContainerID) < 12 || len(c.ContainerID) > 128 || len(c.Name) > 255 || len(c.Image) > 1000 || len(c.State) > 50 || len(c.Status) > 500 || len(c.HealthStatus) > 50 || len(c.ComposeProject) > 255 || len(c.ComposeService) > 255 || len(c.ComposeNumber) > 12 || len(c.ComposeWorkingDir) > 2000 || len(c.SwarmServiceID) > 64 || len(c.SwarmServiceName) > 255 || len(c.SwarmTaskID) > 64 || len(c.SwarmTaskName) > 255 || len(c.RestartPolicy) > 32 || len(c.NoderivoName) > 100 || len(c.NoderivoType) > 50 || len(c.NetworkMode) > 255 || len(c.Ports) > 256 || len(c.TCPEndpoints) > 256 {
			return false
		}
		if c.RestartPolicy != "" && c.RestartPolicy != "no" && c.RestartPolicy != "always" && c.RestartPolicy != "unless-stopped" && c.RestartPolicy != "on-failure" {
			return false
		}
		if c.EndpointScan != "" && c.EndpointScan != "complete" && c.EndpointScan != "unavailable" && c.EndpointScan != "unsupported" {
			return false
		}
		if _, exists := seen[c.ContainerID]; exists {
			return false
		}
		seen[c.ContainerID] = struct{}{}
		for _, p := range c.Ports {
			if (p.Protocol != "tcp" && p.Protocol != "udp" && p.Protocol != "sctp") || p.ContainerPort < 1 || p.ContainerPort > 65535 || p.HostPort < 0 || p.HostPort > 65535 || len(p.HostIP) > 45 {
				return false
			}
		}
		for _, endpoint := range c.TCPEndpoints {
			if endpoint.Port < 1 || endpoint.Port > 65535 || (endpoint.Source != "declared" && endpoint.Source != "listening") || (endpoint.Address != "" && net.ParseIP(endpoint.Address) == nil) || (endpoint.WebProtocol != "" && endpoint.WebProtocol != "http/1.1") {
				return false
			}
		}
	}
	return true
}

func (a *API) setNodeStatus(node *domain.Node) {
	node.LatestAgentVersion = a.agentReleaseVersion
	node.AgentControlOnline = a.tunnels.AgentOnline(node.ID)
	node.AgentUpgradeAvailable = node.AgentControlOnline && node.AgentVersion != nil && *node.AgentVersion != a.agentReleaseVersion && managedUpgradePlatform(*node)
	if node.LastSeenAt == nil {
		node.Status = "UNKNOWN"
		return
	}
	if time.Since(*node.LastSeenAt) <= a.offlineThreshold {
		node.Status = "ONLINE"
	} else {
		node.Status = "OFFLINE"
	}
}

func (a *API) updateNode(w http.ResponseWriter, r *http.Request) {
	in, ok := readNodeInput(w, r)
	if !ok {
		return
	}
	node, err := a.store.UpdateNode(r.Context(), r.PathValue("id"), in)
	if handleStoreError(w, err) {
		return
	}
	if err := a.enrichNode(r.Context(), &node); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (a *API) deleteNode(w http.ResponseWriter, r *http.Request) {
	node, err := a.store.GetNode(r.Context(), r.PathValue("id"))
	if handleStoreError(w, err) {
		return
	}
	if err := a.enrichNode(r.Context(), &node); err != nil {
		a.internalError(w, r, err)
		return
	}
	if node.EffectiveProtected && r.URL.Query().Get("confirm_protected") != "true" {
		writeError(w, http.StatusConflict, "protected_node", "this node is protected; review its roles and hosted resources before removal")
		return
	}
	if handleStoreError(w, a.store.DeleteNode(r.Context(), r.PathValue("id"))) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) replaceToken(w http.ResponseWriter, r *http.Request) {
	token, err := id.Token(32)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if err := a.store.ReplaceNodeToken(r.Context(), r.PathValue("id"), digest(token)); handleStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"token": token})
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request) {
	if handleStoreError(w, a.store.RevokeNodeToken(r.Context(), r.PathValue("id"))) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) auth(next http.Handler, requireCSRF bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || cookie.Value == "" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
			return
		}
		session, err := a.store.GetSession(r.Context(), digest(cookie.Value))
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
			return
		}
		if requireCSRF {
			csrf := r.Header.Get("X-CSRF-Token")
			csrfCookieValue, cookieErr := r.Cookie(csrfCookie)
			if cookieErr != nil || csrf == "" || subtle.ConstantTimeCompare([]byte(csrf), []byte(csrfCookieValue.Value)) != 1 || subtle.ConstantTimeCompare([]byte(digest(csrf)), []byte(session.CSRFHash)) != 1 {
				writeError(w, http.StatusForbidden, "csrf_failed", "invalid CSRF token")
				return
			}
			if session.User.WorkspaceRole == "member" && !memberMutationAllowed(r, session.User.Role) {
				writeError(w, http.StatusForbidden, "workspace_read_only", "only the Workspace owner can change resources")
				return
			}
		}
		if !strings.HasPrefix(r.Pattern, r.Method+" /api/v1/auth/") && !strings.HasPrefix(r.Pattern, r.Method+" /api/v1/admin/") {
			if session.User.WorkspaceID == "" && r.Pattern != "GET /api/v1/workspaces" {
				writeError(w, 403, "workspace_required", "请先加入一个工作空间")
				return
			}
			expected := r.Header.Get("X-Workspace-ID")
			if expected == "" && strings.HasPrefix(r.Pattern, r.Method+" /api/v1/workspaces/{id}") {
				expected = r.PathValue("id")
			}
			if requireCSRF && expected == "" {
				writeError(w, 428, "workspace_required", "请刷新页面，确认操作所属空间")
				return
			}
			if expected != "" && expected != session.User.WorkspaceID {
				writeError(w, 409, "workspace_changed", "当前空间已切换或成员资格已变化，请刷新页面后重新确认")
				return
			}
		}
		ctx := store.WithWorkspace(r.Context(), session.User.WorkspaceID)
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, userKey{}, session.User)))
	})
}

func memberMutationAllowed(r *http.Request, systemRole string) bool {
	if r.Method == http.MethodPost {
		if r.Pattern == "POST /api/v1/workspaces/{id}/owner" {
			return true
		} // Store authorizes the specific offer or acceptance.
		switch r.URL.Path {
		case "/api/v1/auth/recovery-email/request", "/api/v1/auth/recovery-email/confirm", "/api/v1/auth/logout", "/api/v1/auth/password", "/api/v1/auth/workspace", "/api/v1/auth/passkeys/registration", "/api/v1/auth/passkeys/step-up", "/api/v1/auth/passkeys/recovery":
			return true
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/auth/passkeys/registration/") || strings.HasPrefix(r.URL.Path, "/api/v1/auth/passkeys/step-up/") {
			return true
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/access-grants/") && strings.HasSuffix(r.URL.Path, "/approve") {
			return true
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/resources/") && strings.HasSuffix(r.URL.Path, "/web-access-sessions") {
			return true
		}
	}
	if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/web-access-sessions/") {
		return true
	}
	if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/auth/passkeys/") {
		return true
	}
	return systemRole == "admin" && strings.HasPrefix(r.URL.Path, "/api/v1/admin/")
}

func readNodeInput(w http.ResponseWriter, r *http.Request) (domain.NodeInput, bool) {
	var in domain.NodeInput
	if err := decodeJSON(w, r, &in); err != nil {
		return in, false
	}
	in.Name = strings.TrimSpace(in.Name)
	if len(in.Name) < 1 || len(in.Name) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_name", "name must contain 1 to 100 characters")
		return in, false
	}
	if in.SSHHostAlias == nil {
		in.SSHHostAlias = &in.Name
	}
	if !cleanOptional(&in.IPAddress, 45) || !cleanOptional(&in.Provider, 100) || !cleanOptional(&in.Region, 100) || !cleanOptional(&in.SSHHostAlias, 255) || !cleanOptional(&in.Purpose, 500) || !cleanOptional(&in.Owner, 100) {
		writeError(w, http.StatusBadRequest, "field_too_long", "one or more fields exceed the allowed length")
		return in, false
	}
	if in.Environment != nil {
		value := strings.ToLower(strings.TrimSpace(*in.Environment))
		in.Environment = &value
		if !map[string]bool{"production": true, "staging": true, "development": true, "infrastructure": true}[value] {
			writeError(w, http.StatusBadRequest, "invalid_environment", "environment is invalid")
			return in, false
		}
	}
	in.Criticality = strings.ToUpper(strings.TrimSpace(in.Criticality))
	if in.Criticality == "" {
		in.Criticality = "NORMAL"
	}
	if !map[string]bool{"NORMAL": true, "IMPORTANT": true, "CRITICAL": true}[in.Criticality] {
		writeError(w, http.StatusBadRequest, "invalid_criticality", "criticality is invalid")
		return in, false
	}
	in.ProtectionMode = strings.ToUpper(strings.TrimSpace(in.ProtectionMode))
	if in.ProtectionMode == "" {
		in.ProtectionMode = "AUTO"
	}
	if !map[string]bool{"AUTO": true, "PROTECTED": true, "UNPROTECTED": true}[in.ProtectionMode] {
		writeError(w, http.StatusBadRequest, "invalid_protection_mode", "protection_mode is invalid")
		return in, false
	}
	cleanRoles := make([]string, 0, len(in.ManualRoles))
	seenRoles := map[string]bool{}
	for _, role := range in.ManualRoles {
		role = strings.TrimSpace(role)
		if role == "" || len(role) > 50 || seenRoles[role] {
			continue
		}
		seenRoles[role] = true
		cleanRoles = append(cleanRoles, role)
	}
	if len(cleanRoles) > 20 {
		writeError(w, http.StatusBadRequest, "too_many_roles", "at most 20 manual roles are allowed")
		return in, false
	}
	in.ManualRoles = cleanRoles
	if in.RoleOverrides == nil {
		in.RoleOverrides = map[string]string{}
	}
	for key, state := range in.RoleOverrides {
		if len(key) > 50 || (state != "confirmed" && state != "hidden") {
			writeError(w, http.StatusBadRequest, "invalid_role_override", "role override is invalid")
			return in, false
		}
	}
	if in.IPAddress != nil && net.ParseIP(*in.IPAddress) == nil {
		writeError(w, http.StatusBadRequest, "invalid_ip_address", "ip_address must be a valid IPv4 or IPv6 address")
		return in, false
	}
	return in, true
}

func validSlug(value string) bool {
	if len(value) < 1 || len(value) > 63 || value[0] == '-' || value[len(value)-1] == '-' {
		return false
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			return false
		}
	}
	return true
}

func slugify(value string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	result := strings.Trim(b.String(), "-")
	if result == "" {
		return "service"
	}
	if len(result) > 63 {
		result = strings.Trim(result[:63], "-")
	}
	return result
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func cleanOptional(value **string, max int) bool {
	if *value == nil {
		return true
	}
	v := strings.TrimSpace(**value)
	if v == "" {
		*value = nil
		return true
	}
	if len(v) > max {
		return false
	}
	*value = &v
	return true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeJSONLimit(w, r, dst, 1<<20)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return err
	}
	if dec.Decode(&struct{}{}) == nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain one JSON value")
		return errors.New("multiple JSON values")
	}
	return nil
}

func (a *API) setCookie(w http.ResponseWriter, name, value string, expires time.Time, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Expires: expires, MaxAge: int(time.Until(expires).Seconds()), HttpOnly: httpOnly, Secure: a.cookieSecure, SameSite: http.SameSiteStrictMode})
}

func (a *API) clearCookie(w http.ResponseWriter, name string, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: httpOnly, Secure: a.cookieSecure, SameSite: http.SameSiteStrictMode})
}

func (a *API) internalError(w http.ResponseWriter, r *http.Request, err error) {
	a.logger.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
}

func (a *API) recoverAndLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				a.logger.Error("panic", "value", recovered)
				writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func handleStoreError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, store.ErrWorkspaceConflict) {
		writeError(w, 409, "workspace_conflict", "空间状态已变化，或账号仍负责工作空间。请刷新并核对负责人。")
		return true
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
		return true
	}
	if errors.Is(err, store.ErrImmutableService) {
		writeError(w, http.StatusConflict, "builtin_service", "the built-in service is immutable")
		return true
	}
	if errors.Is(err, store.ErrAutoResourceArchive) {
		writeError(w, http.StatusConflict, "auto_resource", "automatically discovered resources can be hidden instead of removed")
		return true
	}
	if errors.Is(err, store.ErrCandidateFinalized) {
		writeError(w, http.StatusConflict, "candidate_finalized", "candidate is already classified or ignored")
		return true
	}
	if errors.Is(err, store.ErrCandidateStale) {
		writeError(w, http.StatusConflict, "candidate_stale", "candidate must be observed again before it can be managed")
		return true
	}
	if errors.Is(err, store.ErrPlacementConflict) {
		writeError(w, http.StatusConflict, "placement_conflict", "this runtime would add an ambiguous Placement; create a new Component instead")
		return true
	}
	writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	return true
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
func boundedInt(raw string, fallback, min, max int) int {
	n, err := strconv.Atoi(raw)
	if err != nil || n < min {
		return fallback
	}
	if n > max {
		return max
	}
	return n
}
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

type loginAttempt struct {
	failures    int
	windowStart time.Time
}
type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string]loginAttempt
}

func newLoginLimiter() *loginLimiter { return &loginLimiter{attempts: make(map[string]loginAttempt)} }
func (l *loginLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.attempts[key]
	return now.Sub(a.windowStart) >= 5*time.Minute || a.failures < 5
}
func (l *loginLimiter) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.attempts[key]
	if a.windowStart.IsZero() || now.Sub(a.windowStart) >= 5*time.Minute {
		a = loginAttempt{windowStart: now}
	}
	a.failures++
	l.attempts[key] = a
}
func (l *loginLimiter) success(key string) { l.mu.Lock(); defer l.mu.Unlock(); delete(l.attempts, key) }
