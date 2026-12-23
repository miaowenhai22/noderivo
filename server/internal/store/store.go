package store

import (
	"context"
	"errors"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
)

var ErrNotFound = errors.New("not found")
var ErrImmutableService = errors.New("built-in service is immutable")
var ErrCandidateFinalized = errors.New("candidate is already finalized")
var ErrCandidateStale = errors.New("candidate has not been observed recently")
var ErrPlacementConflict = errors.New("candidate would add an ambiguous placement")
var ErrEndpointUnsupported = errors.New("container TCP endpoint requires a supported network address or a loopback host publication")
var ErrAutoResourceArchive = errors.New("automatically discovered resources can be hidden but not archived")
var ErrInvalidCredentials = errors.New("invalid credentials")

type Store interface {
	AuthenticateUser(context.Context, string) (domain.User, string, error)
	ListUsers(context.Context) ([]domain.User, error)
	CreateUser(context.Context, string, string, string) (domain.User, error)
	SetUserEmail(context.Context, string, string) (domain.User, error)
	SetUserStatus(context.Context, string, string) (domain.User, error)
	ResetUserPassword(context.Context, string, string) (domain.User, error)
	ChangePassword(context.Context, string, string, string) error
	ListTunnelAudits(context.Context, int) ([]domain.TunnelAudit, error)
	CreateSession(context.Context, string, string, string, time.Time, ...string) error
	GetSession(context.Context, string) (domain.Session, error)
	DeleteSession(context.Context, string) error
	DeleteExpiredSessions(context.Context) error
	ListBusinesses(context.Context) ([]domain.Business, error)
	CreateBusiness(context.Context, domain.BusinessInput) (domain.Business, error)
	GetBusinessBySlug(context.Context, string) (domain.Business, error)
	ListBusinessServices(context.Context, string) ([]domain.Service, error)
	ListServiceBusinessLinks(context.Context, string) ([]domain.BusinessServiceLink, error)
	ReplaceServiceBusinessLinks(context.Context, string, []domain.BusinessServiceLink) error
	ListServiceCandidates(context.Context, string) ([]domain.ServiceCandidate, error)
	GetServiceCandidate(context.Context, string) (domain.ServiceCandidate, error)
	ClassifyServiceCandidate(context.Context, string, domain.CandidateClassificationInput) (domain.Component, error)
	IgnoreServiceCandidate(context.Context, string) (domain.ServiceCandidate, error)
	ListServices(context.Context, string) ([]domain.Service, error)
	CreateService(context.Context, domain.ServiceInput) (domain.Service, error)
	GetService(context.Context, string) (domain.Service, error)
	ValidateDockerTunnelTarget(context.Context, domain.Service) error
	UpdateService(context.Context, string, domain.ServiceInput) (domain.Service, error)
	DeleteService(context.Context, string) error
	GetServiceBySelector(context.Context, string) (domain.Service, error)
	CreateCLIToken(context.Context, string, string, string, time.Time, ...string) (string, error)
	AuthenticateCLIToken(context.Context, string) (domain.CLIToken, error)
	RevokeCLIToken(context.Context, string) error
	CreateTunnelAudit(context.Context, string, string, domain.TunnelAuditInput) (string, error)
	UpdateTunnelAudit(context.Context, string, string, string, *string) error
	ActivateRelayTunnelAudit(context.Context, string, string, string) error
	FinalizeRelayTunnelAudit(context.Context, string, string, string, string, int64, int64) error

	ListNodes(context.Context, int, int) ([]domain.Node, error)
	GetNodeBySelector(context.Context, string) (domain.Node, error)
	CreateNode(context.Context, domain.NodeInput) (domain.Node, error)
	GetNode(context.Context, string) (domain.Node, error)
	GetNodeMetrics(context.Context, string) (domain.NodeMetrics, error)
	ListNodeComposeProjects(context.Context, string) ([]domain.ComposeProject, error)
	ListNodeContainers(context.Context, string, int, int) ([]domain.Container, error)
	ListNodeSystemServices(context.Context, string) ([]domain.SystemService, error)
	ListNodeIngressRoutes(context.Context, string) ([]domain.IngressRoute, error)
	ListBusinessGroupingRules(context.Context) ([]domain.BusinessGroupingRule, error)
	UpsertBusinessGroupingRule(context.Context, domain.BusinessGroupingRule) error
	DeleteBusinessGroupingRule(context.Context, string) error
	ListNodeEvents(context.Context, string, int) ([]domain.ResourceEvent, error)
	GetContainer(context.Context, string) (domain.Container, error)
	GetOverview(context.Context, time.Duration, time.Duration) (domain.Overview, error)
	ListProblems(context.Context, int, int, time.Duration, time.Duration) ([]domain.Problem, error)
	ReconcileProblems(context.Context, time.Duration, time.Duration) error
	UpdateNode(context.Context, string, domain.NodeInput) (domain.Node, error)
	DeleteNode(context.Context, string) error
	ReplaceNodeToken(context.Context, string, string) error
	RevokeNodeToken(context.Context, string) error
	AuthenticateNodeToken(context.Context, string) (string, error)
	TouchNode(context.Context, string, string) error
	ApplyInventory(context.Context, string, string, protocol.Inventory, time.Time) error
	ObserveNodeSource(context.Context, string, string, time.Time) error
	RequestAgentUpgrade(context.Context, string, string) error
	UpdateAgentUpgrade(context.Context, string, string, string, string) error
	ApplyReport(context.Context, string, protocol.Report) (bool, error)
}

// ProductStore is the normalized Business-first read model. It is separate
// from Store so transport-focused test doubles and the qualified Agent write
// path do not need to pretend that Service is the long-term product model.
type ProductStore interface {
	ListBusinessSummaries(context.Context) ([]domain.BusinessSummary, error)
	ListBusinessComponents(context.Context, string) ([]domain.Component, error)
	GetComponent(context.Context, string) (domain.Component, error)
	ResolveCapability(context.Context, string, string, string) (domain.CapabilityResolution, error)
}

// UsabilityStore is the Resource-first product lifecycle layered over the
// qualified transport schema. Components remain the internal storage name.
type UsabilityStore interface {
	ProductStore
	ListResources(context.Context, string, string, string, bool) ([]domain.Component, error)
	GetResource(context.Context, string) (domain.Component, error)
	UpdateResource(context.Context, string, domain.ResourceInput) (domain.Component, error)
	SetResourceLabel(context.Context, string, string) (domain.Component, error)
	SetResourceFlags(context.Context, string, *bool, *bool) (domain.Component, error)
	ArchiveResource(context.Context, string) error
	SetResourceBusiness(context.Context, string, string, bool) (domain.Component, error)
	ReplaceResourceBusinesses(context.Context, string, []string) (domain.Component, error)
	UpdateBusiness(context.Context, string, domain.BusinessInput) (domain.Business, error)
	DeleteBusiness(context.Context, string) error
	RestoreServiceCandidate(context.Context, string) (domain.ServiceCandidate, error)
	ResolveResourceCapability(context.Context, string, string, string) (domain.CapabilityResolution, error)
}

// WebAccessStore is a Server-only foundation. It is deliberately separate
// from the qualified CLI/Agent Store interface and exposes no arbitrary dial.
type WebAccessStore interface {
	GetWebAccessTarget(context.Context, string) (WebAccessTarget, error)
	ConfirmHTTPProfile(context.Context, string, string, string) (HTTPProfile, error)
	GetApprovedHTTPProfile(context.Context, string) (HTTPProfile, domain.Service, error)
	DisableHTTPProfile(context.Context, string, string) error
	CreateWebAccessAudit(context.Context, string, string, string) (string, error)
	ActivateWebAccessAudit(context.Context, string, string) error
	FinalizeWebAccessAudit(context.Context, string, string, string, string, int64, int64) error
	ReconcileWebAccessAuditsAfterRestart(context.Context) (int64, error)
}

// WorkspaceMembershipStore extends Console authorization without changing
// the personal Workspace contract used by existing CLI tokens and Agents.
type WorkspaceMembershipStore interface {
	ListAccessibleWorkspaces(context.Context, string) ([]WorkspaceAccess, error)
	SetSessionWorkspace(context.Context, string, string, string) error
	ListWorkspaceMembers(context.Context, string, string) ([]WorkspaceMember, error)
	AddWorkspaceMember(context.Context, string, string, string) (WorkspaceMember, error)
	RemoveWorkspaceMember(context.Context, string, string, string) error
}
