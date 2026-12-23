import { t } from './i18n'
export interface NodeRecord {
  id: string
  name: string
  ip_address: string | null
  provider: string | null
  region: string | null
  environment: 'production' | 'staging' | 'development' | 'infrastructure' | null
  purpose: string | null
  owner: string | null
  criticality: 'NORMAL' | 'IMPORTANT' | 'CRITICAL'
  protection_mode: 'AUTO' | 'PROTECTED' | 'UNPROTECTED'
  manual_roles: string[]
  role_overrides: Record<string, 'confirmed' | 'hidden'>
  roles: NodeRole[]
  hosting: HostedResource[]
  suggested_purpose: string
  effective_protected: boolean
  impact: NodeImpact
  ingress_routes: IngressRoute[]
  ssh_host_alias: string | null
  hostname: string | null
  os: string | null
  os_version: string | null
  architecture: string | null
  cpu_cores: number | null
  memory_total: number | null
  last_seen_at: string | null
  system_last_success_at: string | null
  metrics_last_success_at: string | null
  docker_last_success_at: string | null
  docker_last_attempt_at: string | null
  system_error_code: string | null
  metrics_error_code: string | null
  docker_error_code: string | null
  agent_version: string | null
  desired_agent_version: string | null
  agent_upgrade_status: 'REQUESTED' | 'ACCEPTED' | 'DOWNLOADING' | 'INSTALLING' | 'SUCCEEDED' | 'FAILED' | null
  agent_upgrade_error: string | null
  agent_upgrade_requested_at: string | null
  agent_upgrade_completed_at: string | null
  latest_agent_version: string
  agent_upgrade_available: boolean
  agent_control_online: boolean
  identity: {
    node_id: string
    machine_id: string | null
    hostname: string | null
    os: string | null
    os_version: string | null
    architecture: string | null
    agent_version: string | null
  }
  local_network: {
    primary_address: NetworkAddress | null
    interfaces: NetworkInterface[]
    observed_at: string | null
    changed_at: string | null
    snapshot_changed_at: string | null
  }
  observed_source: { address: string; observed_at: string; changed_at: string } | null
  status: 'UNKNOWN' | 'ONLINE' | 'OFFLINE'
  created_at: string
  updated_at: string
}

export interface NetworkAddress { address: string; prefix: number; family: 'ipv4' | 'ipv6' }
export interface NetworkInterface { name: string; state: 'up' | 'down' | ''; default_route: boolean; addresses: NetworkAddress[] }

export interface BusinessSystem {
  id: string
  name: string
  name_source: 'auto' | 'manual'
  status: 'HEALTHY' | 'OFFLINE' | 'UNKNOWN'
  domains: string[]
  entry_points: Array<{ entry_key: string; domain: string; upstreams: string[]; redirects?: string[] }>
  nodes: Array<{ id: string; name: string; status: string }>
  upstreams: string[]
  impact: 'LOW' | 'HIGH'
}

export interface BusinessRecord {
  id: string
  slug: string
  name: string
  description: string | null
  created_at: string
  updated_at: string
	component_count: number
	health: 'HEALTHY' | 'ATTENTION' | 'EMPTY'
}

export interface ComponentCapabilityRecord {
	id: string
	component_id: string
	type: 'ssh' | 'postgres' | 'tcp'
	status: 'AVAILABLE' | 'UNAVAILABLE' | 'UNKNOWN'
}

export interface ComponentPlacementRecord {
	id: string
	component_id: string
	node_id: string
	node_name: string
	runtime_type: 'systemd' | 'docker'
	runtime_ref: string | null
	endpoint_type: 'tcp' | 'docker' | string
	dial_strategy?: 'host_tcp' | 'docker_ip' | 'docker_ip_socket_fallback'
	updated_at: string
	status: 'UNKNOWN' | 'RUNNING' | 'STOPPED' | 'DEGRADED'
	source: 'manual' | 'discovery' | 'builtin' | 'migration'
}

export interface ComponentRecord {
	id: string
	slug: string
	name: string
	display_name: string
  needs_review: boolean
  display_label?: string
	kind: string
	status: 'UNKNOWN' | 'RUNNING' | 'STOPPED' | 'DEGRADED'
	display_status: 'UNKNOWN' | 'ONLINE' | 'OFFLINE' | 'RUNNING' | 'STOPPED' | 'DEGRADED' | 'UNREACHABLE'
	location_summary: string
	available_actions: Array<'ssh' | 'postgres' | 'tcp'>
	favorite: boolean
	hidden: boolean
	auto_discovered: boolean
	discovery_state: 'CURRENT' | 'MISSING'
	last_discovered_at: string | null
	container_name: string | null
	container_image: string | null
	container_network_mode: string | null
	compose_project: string | null
	compose_service: string | null
	tcp_port: number | null
	service_hint: string | null
	web_protocol: 'http/1.1' | null
	endpoint_source: 'declared' | 'listening' | 'inferred' | null
	endpoint_declared: boolean
	endpoint_listening: boolean
	listen_address: string | null
	source: 'manual' | 'discovery' | 'builtin' | 'migration'
	capabilities: ComponentCapabilityRecord[]
	placements: ComponentPlacementRecord[]
	businesses: BusinessRecord[]
}

export interface ServiceCandidateRecord {
  id: string
  node_id: string
  node_name: string
	node_provider: string | null
  discovery_key: string
  suggested_name: string
  type: string
  runtime_type: string
	runtime_ref: string | null
  endpoint_type: string
  endpoint_host: string
  endpoint_port: number
	internal_host: string | null
	internal_port: number | null
  status: string
	state: string
	classified_component_id: string | null
  last_seen_at: string
}

export interface IngressRoute {
  source: string
  key: string
  instance: string
  resource_id?: string
  route_id: string
  hostname: string
  entrypoint: string
  tls_enabled: boolean
  tls?: { status: string; error_code?: string; checked_at?: string; expires_at?: string; days_remaining?: number; connect_address?: string; network_view?: string }
  discovery_status: 'current' | 'stale'
  discovery_error?: string
  domains: string[]
  listeners: string[]
  upstreams: string[]
  last_seen_at: string
}

export interface NodeRole {
  key: string
  label: string
  source: 'inferred' | 'manual'
  confidence: 'high' | 'medium' | 'confirmed'
  state: 'suggested' | 'confirmed' | 'hidden'
  evidence: string[]
}

export interface HostedResource {
  category: 'core' | 'network' | 'application' | 'data'
  kind: 'service' | 'component' | 'compose' | 'system'
  name: string
  status: string
  detail: string
}

export interface NodeImpact {
  risk: 'LOW' | 'WARNING' | 'CRITICAL'
  known: Array<{ severity: 'INFO' | 'WARNING' | 'CRITICAL'; label: string; evidence: string }>
  unknowns: string[]
}

export interface ResourceEvent {
  resource_type: string
  resource_name: string
  event_type: string
  detail: string
  occurred_at: string
}

export interface Overview {
  nodes: number
  online_nodes: number
  offline_nodes: number
  unknown_nodes: number
  containers: number
  running_containers: number
  stale_containers: number
  problems: number
  info_problems: number
  pending_problems: number
  attention: number
}

export interface Problem {
  id: string
  type: string
  severity: 'INFO' | 'WARNING' | 'CRITICAL'
  node_id: string
  node_name: string
  workload_id: string | null
  workload_name: string | null
  resource_key: string | null
  message: string
  detected_at: string
  last_observed_at: string
  confirmed: boolean
  acknowledged_at: string | null
}

export interface ComposeProject {
  id: string
  node_id: string
  name: string
  working_directory: string | null
  container_count: number
  running_count: number
  unhealthy_count: number
  status: 'RUNNING' | 'DEGRADED' | 'STOPPED' | 'UNKNOWN'
  last_seen_at: string
  stale: boolean
}

export interface Port { protocol: string; container_port: number; host_ip?: string; host_port?: number }

export interface ContainerRecord {
  id: string
  node_id: string
  node_name: string
  container_id: string
  name: string
  image: string
  state: string
  status: string
  health_status: string | null
  created_at: string | null
  started_at: string | null
  finished_at: string | null
  restart_count: number
  exit_code: number | null
  ports: Port[]
  compose_project_id: string | null
  compose_project: string | null
  compose_service: string | null
  compose_oneoff: boolean
  details_collected_at: string | null
  last_seen_at: string
  stale: boolean
}

export interface NodeInput {
  name: string
  ip_address: string | null
  provider: string | null
  region: string | null
  ssh_host_alias?: string | null
  environment?: NodeRecord['environment']
  purpose?: string | null
  owner?: string | null
  criticality?: NodeRecord['criticality']
  protection_mode?: NodeRecord['protection_mode']
  manual_roles?: string[]
  role_overrides?: NodeRecord['role_overrides']
}

export interface ConnectPlan {
	business?: BusinessRecord
	component: ComponentRecord
	capability: ComponentCapabilityRecord
	placement: ComponentPlacementRecord
	service_id: string
	transport: { type: 'relay' }
  target: { host: string; port: number }
  client: { scheme: string }
}

export interface NodeMetrics {
  node_id: string
  cpu_usage_percent: number | null
  memory_total: number
  memory_used: number
  memory_usage_percent: number
  disks: Array<{ mount_point: string; filesystem: string; total: number; used: number; available: number; usage_percent: number }>
  load_1: number
  load_5: number
  load_15: number
  uptime_seconds: number
  sampled_at: string
  stale: boolean
}

interface APIErrorBody { error?: { message?: string; code?: string } }

export interface UserIdentity { id: string; username: string; email?: string; role: 'admin' | 'user'; status: 'active' | 'disabled'; workspace_id: string; created_at: string; updated_at: string }
export interface WorkspaceSettings {
  mesh?: {
    manage: boolean
    persistent: boolean
    changes?: { reason?: string; probe_ms: number; node: string; gateway: string; since: string }[]
    gateways: { weight: number; maintenance: boolean; automatic: boolean; capacity: number; load: number; peer_ms?: Record<string,number>; priority: number; diagnostic?: string; id: string; region: string; origin: string; ingress: boolean; agent: boolean; online: boolean; peers: Record<string, boolean>; addresses?: Record<string,string> }[]
    agents: Record<string, { gateway: string; since: string }>
    routes: { node: string; ingress: string; target: string; operation: string; status: string; up: number; down: number }[]
  }
  preferences: { default: string; nodes: Record<string, string> }
  official?: Record<string, boolean>
  gateways: string[]
  inherited: string
}
// Controller 052 sends kind and only permits handover for its team workspaces.
export interface ManagedWorkspace { can_delete?: boolean; kind?: 'personal' | 'team'; enabled_profiles: number; id: string; name: string; owner_id: string; owner_name: string; owner_status: string }
export interface WorkspaceAccess { kind?: 'personal' | 'team'; enabled_profiles: number; last_recovery?: string; next_owner_id?: string; id: string; name: string; role: 'owner' | 'member' }
export interface WorkspaceMember { user_id: string; username: string; role: 'owner' | 'member' }
export interface TunnelAuditRecord { id: string; resource_name: string; action: string; status: string; user_name: string; started_at: string }

function csrfToken(): string {
  const value = document.cookie.split('; ').find((part) => part.startsWith('noderivo_csrf='))
  return value ? decodeURIComponent(value.slice(value.indexOf('=') + 1)) : ''
}

let pageWorkspace = ''
export function setPageWorkspace(id: string) { pageWorkspace = id }

async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  const headers = new Headers(options.headers)
  const expected = path.startsWith('/api/v1/auth/') || path.startsWith('/api/v1/admin/') ? '' : pageWorkspace
  if (expected) headers.set('X-Workspace-ID', expected)
  if (options.body) headers.set('Content-Type', 'application/json')
  if (options.method && !['GET', 'HEAD'].includes(options.method)) headers.set('X-CSRF-Token', csrfToken())
  const response = await fetch(path, { ...options, headers, credentials: 'same-origin' })
  if (expected && expected !== pageWorkspace) throw new Error(t('当前空间已切换，请重新确认'))
  if (response.status === 401) window.dispatchEvent(new Event('noderivo:unauthorized'))
  if (!response.ok) {
    const body = await response.json().catch(() => ({})) as APIErrorBody
    const error = new Error(body.error?.message || t('请求失败 ({0})', response.status)) as Error & { code?: string; status: number }
    error.status = response.status
    error.code = body.error?.code
    throw error
  }
  if (response.status === 204) return undefined as T
  return response.json() as Promise<T>
}

export interface MailRoute {implicit_tls?: boolean; host: string; port: number; from: string; user: string; has_password: boolean}
export interface MailSettings { revision: number; source: string; active: MailRoute | null; draft: MailRoute | null; signup: boolean; key_ready: boolean; test_result: string; tested_at: string | null }
export const api = {
  recoveryEmail: () => request<{ verified_email: string; required: boolean }>('/api/v1/auth/recovery-email'),
  requestRecoveryEmail: (email: string, password: string) => request<void>('/api/v1/auth/recovery-email/request', { method: 'POST', body: JSON.stringify({ email, password }) }),
  confirmRecoveryEmail: (code: string) => request<void>('/api/v1/auth/recovery-email/confirm', { method: 'POST', body: JSON.stringify({ code }) }),
  platformMail: () => request<MailSettings>('/api/v1/admin/mail'),
  updateMail: (action: 'draft' | 'test' | 'activate' | 'signup', body: object) =>
    request<MailSettings>(`/api/v1/admin/mail/${action}`, { method: 'POST', body: JSON.stringify(body) }),
  accountOptions: () => request<{ signup: boolean; recovery: boolean }>('/api/v1/auth/options'),
  requestAccountEmail: (purpose: 'signup' | 'reset', email: string) =>
    request<void>(`/api/v1/auth/email/${purpose}/request`, { method: 'POST', body: JSON.stringify({ email }) }),
  completeAccountEmail: (purpose: 'signup' | 'reset', token: string, username: string, password: string) =>
    request<void>(`/api/v1/auth/email/${purpose}/complete`, { method: 'POST', body: JSON.stringify({ token, username, password }) }),
  me: () => request<UserIdentity>('/api/v1/auth/me'),
  passkeys: () => request<{ items: Array<{ id: string; name: string; created_at: string; last_used_at?: string }> }>('/api/v1/auth/passkeys'),
  beginPasskeyRegistration: (name: string, password: string) => request<{ challenge_id: string; options: { publicKey: Record<string, unknown> } }>('/api/v1/auth/passkeys/registration', { method: 'POST', body: JSON.stringify({ name, password }) }),
  finishPasskeyRegistration: (id: string, credential: object) => request<{ id: string; name: string; recovery_codes: string[] }>(`/api/v1/auth/passkeys/registration/${encodeURIComponent(id)}`, { method: 'POST', body: JSON.stringify(credential) }),
	 recoverPasskeys: (password: string, code: string) => request<void>('/api/v1/auth/passkeys/recovery', { method: 'POST', body: JSON.stringify({ password, code }) }),
  beginPasskeyStepUp: () => request<{ challenge_id: string; options: { publicKey: Record<string, unknown> } }>('/api/v1/auth/passkeys/step-up', { method: 'POST' }),
  finishPasskeyStepUp: (id: string, credential: object) => request<{ verified: boolean; factor: string }>(`/api/v1/auth/passkeys/step-up/${encodeURIComponent(id)}`, { method: 'POST', body: JSON.stringify(credential) }),
  revokePasskey: (id: string) => request<void>(`/api/v1/auth/passkeys/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  resourceAccessPolicy: (id: string) => request<{ resource_id: string; level: 'standard' | 'protected' | 'sensitive'; revision: number }>(`/api/v1/resources/${encodeURIComponent(id)}/access-policy`),
  setResourceAccessPolicy: (id: string, level: 'standard' | 'protected' | 'sensitive') => request<{ resource_id: string; level: 'standard' | 'protected' | 'sensitive'; revision: number }>(`/api/v1/resources/${encodeURIComponent(id)}/access-policy`, { method: 'PATCH', body: JSON.stringify({ level }) }),
  cliGrantApproval: (id: string) => request<{ request_id: string; resource_id: string; resource_name: string; policy: string; device_fingerprint: string; approved: boolean; expires_at: string }>(`/api/v1/access-grants/${encodeURIComponent(id)}`),
  approveCLIGrant: (id: string) => request<{ approved: boolean; expires_at: string }>(`/api/v1/access-grants/${encodeURIComponent(id)}/approve`, { method: 'POST' }),
  login: (username: string, password: string) => request<{ user: UserIdentity; username: string; role: string }>('/api/v1/auth/login', { method: 'POST', body: JSON.stringify({ username, password }) }),
  logout: () => request<void>('/api/v1/auth/logout', { method: 'POST' }),
  workspaces: () => request<{ active_workspace_id: string; items: WorkspaceAccess[] }>('/api/v1/workspaces'),
  managedWorkspaces: () => request<{items: ManagedWorkspace[]; owner_recovery_enabled: boolean}>('/api/v1/admin/workspaces'),
  deleteUnusedWorkspace: (id: string) => request<void>(`/api/v1/admin/workspaces/${encodeURIComponent(id)}`, {method: 'DELETE'}),
  createWorkspace: (name: string, owner_id: string, request_id: string) => request<{id: string}>('/api/v1/admin/workspaces', {method: 'POST', body: JSON.stringify({name, owner_id, request_id})}),
  changeWorkspaceOwner: (id: string, action: 'offer' | 'accept' | 'cancel' | 'recover', target_id = '', reason = '', expected_owner_id = '') => request<void>(`/api/v1/${action === 'recover' ? 'admin/' : ''}workspaces/${encodeURIComponent(id)}/owner`, {method: 'POST', body: JSON.stringify({action, target_id, reason, expected_owner_id})}),
  gatewayPolicy: (id: string, policy: { automatic: boolean; maintenance: boolean; weight: number; capacity: number }) => request<void>(`/api/v1/admin/gateways/${encodeURIComponent(id)}/policy`, { method: 'PUT', body: JSON.stringify(policy) }),
  gatewayPriority: (id: string, priority: number) => request<void>(`/api/v1/admin/gateways/${encodeURIComponent(id)}/priority`, { method: 'PUT', body: JSON.stringify({ priority }) }),
  workspaceSettings: (id: string) => request<WorkspaceSettings>(`/api/v1/workspaces/${encodeURIComponent(id)}/settings`),
  renameWorkspace: (id: string, name: string) => request<void>(`/api/v1/workspaces/${encodeURIComponent(id)}/settings`, { method: 'PATCH', body: JSON.stringify({ name }) }),
  setGateway: (id: string, node: string, origin: string) => request<void>(`/api/v1/workspaces/${encodeURIComponent(id)}${node ? '/nodes/' + encodeURIComponent(node) : ''}/gateway`, { method: 'PUT', body: JSON.stringify({ origin }) }),
  switchWorkspace: (workspaceId: string) => request<{ user: UserIdentity }>('/api/v1/auth/workspace', { method: 'POST', body: JSON.stringify({ workspace_id: workspaceId }) }),
  workspaceMembers: (workspaceId: string) => request<{ items: WorkspaceMember[] }>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/members`),
  addWorkspaceMember: (workspaceId: string, username: string) => request<WorkspaceMember>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/members`, { method: 'POST', body: JSON.stringify({ username }) }),
  removeWorkspaceMember: (workspaceId: string, userId: string) => request<void>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/members/${encodeURIComponent(userId)}`, { method: 'DELETE' }),
  changePassword: (currentPassword: string, newPassword: string) => request<void>('/api/v1/auth/password', { method: 'POST', body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }) }),
  users: () => request<{ items: UserIdentity[] }>('/api/v1/admin/users'),
  createUser: (username: string, email: string, password: string) => request<UserIdentity>('/api/v1/admin/users', { method: 'POST', body: JSON.stringify({ username, email, password }) }),
  setUserEmail: (id: string, email: string) => request<UserIdentity>(`/api/v1/admin/users/${encodeURIComponent(id)}/email`, { method: 'PATCH', body: JSON.stringify({ email }) }),
  setUserStatus: (id: string, status: 'active' | 'disabled', emergency_reason?: string) => request<UserIdentity>(`/api/v1/admin/users/${encodeURIComponent(id)}/status`, { method: 'PATCH', body: JSON.stringify({ status, emergency_reason }) }),
  resetUserPassword: (id: string, password: string) => request<UserIdentity>(`/api/v1/admin/users/${encodeURIComponent(id)}/password`, { method: 'POST', body: JSON.stringify({ password }) }),
  audits: () => request<{ items: TunnelAuditRecord[] }>('/api/v1/audits'),
  nodes: () => request<{ items: NodeRecord[]; business_systems?: BusinessSystem[] }>('/api/v1/nodes'),
  businesses: () => request<{ items: BusinessRecord[] }>('/api/v1/businesses'),
	business: (slug: string) => request<{ business: BusinessRecord; components: ComponentRecord[] }>(`/api/v1/businesses/${encodeURIComponent(slug)}`),
	businessComponents: (slug: string) => request<{ business: BusinessRecord; items: ComponentRecord[] }>(`/api/v1/businesses/${encodeURIComponent(slug)}/components`),
	component: (id: string) => request<ComponentRecord>(`/api/v1/components/${encodeURIComponent(id)}`),
	connectCapability: (business: string, component: string, capability: string) => request<ConnectPlan>(`/api/v1/businesses/${encodeURIComponent(business)}/components/${encodeURIComponent(component)}/capabilities/${encodeURIComponent(capability)}/connect`),
  createBusiness: (input: { slug: string; name: string; description: string | null }) => request<BusinessRecord>('/api/v1/businesses', { method: 'POST', body: JSON.stringify(input) }),
  updateBusiness: (slug: string, input: { slug: string; name: string; description: string | null }) => request<BusinessRecord>(`/api/v1/businesses/${encodeURIComponent(slug)}`, { method: 'PATCH', body: JSON.stringify(input) }),
  deleteBusiness: (slug: string) => request<void>(`/api/v1/businesses/${encodeURIComponent(slug)}`, { method: 'DELETE' }),
  resources: (params = '') => request<{ items: ComponentRecord[] }>(`/api/v1/resources${params}`),
  resourceHTTPProfiles: () => request<Array<{ resource_id: string; enabled: boolean; revision: number }>>('/api/v1/resource-http-profiles'),
  confirmResourceHTTP: (id: string) => request<{ resource_id: string; enabled: boolean; revision: number }>(`/api/v1/resources/${encodeURIComponent(id)}/http-profile`, { method: 'POST', body: JSON.stringify({ confirm_http: true }) }),
  disableResourceHTTP: (id: string) => request<void>(`/api/v1/resources/${encodeURIComponent(id)}/http-profile`, { method: 'DELETE' }),
  createWebAccessSession: (id: string, path?: string) => request<{ session_id: string; access_url: string; expires_at: string; handoff_code: string; handoff_path: string }>(`/api/v1/resources/${encodeURIComponent(id)}/web-access-sessions`, { method: 'POST', ...(path ? { body: JSON.stringify({ path }) } : {}) }),
  resource: (id: string) => request<ComponentRecord>(`/api/v1/resources/${encodeURIComponent(id)}`),
  updateResource: (id: string, input: { name: string; slug: string; business_ids: string[] }) => request<ComponentRecord>(`/api/v1/resources/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(input) }),
  setResourceLabel: (id: string, label: string) => request<ComponentRecord>(`/api/v1/resources/${encodeURIComponent(id)}/display-name`, { method: 'PATCH', body: JSON.stringify({ display_label: label }) }),
  setResourceFlags: (id: string, input: { favorite?: boolean; hidden?: boolean }) => request<ComponentRecord>(`/api/v1/resources/${encodeURIComponent(id)}/flags`, { method: 'PATCH', body: JSON.stringify(input) }),
  setResourceBusiness: (id: string, businessID: string, linked: boolean) => request<ComponentRecord>(`/api/v1/resources/${encodeURIComponent(id)}/businesses`, { method: 'PATCH', body: JSON.stringify({business_id: businessID, linked}) }),
  replaceResourceBusinesses: (id: string, businessIDs: string[]) => request<ComponentRecord>(`/api/v1/resources/${encodeURIComponent(id)}/businesses`, { method: 'PUT', body: JSON.stringify({ business_ids: businessIDs }) }),
  archiveResource: (id: string) => request<void>(`/api/v1/resources/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  connectResource: (resource: string, action: string, business = '', placementID = '', nodeID = '') => {
    const path = business ? `/api/v1/businesses/${encodeURIComponent(business)}/resources/${encodeURIComponent(resource)}/actions/${encodeURIComponent(action)}/connect` : `/api/v1/resources/${encodeURIComponent(resource)}/actions/${encodeURIComponent(action)}/connect`
    const query = new URLSearchParams()
    if (placementID) query.set('placement_id', placementID)
    if (nodeID) query.set('node_id', nodeID)
    return request<ConnectPlan>(path + (query.size ? `?${query}` : ''))
  },
  saveBusinessRule: (entryKey: string, businessId: string, name: string) => request<BusinessSystem>('/api/v1/business-rules/' + encodeURIComponent(entryKey), { method: 'PUT', body: JSON.stringify({ business_id: businessId, name }) }),
  deleteBusinessRule: (entryKey: string) => request<void>('/api/v1/business-rules/' + encodeURIComponent(entryKey), { method: 'DELETE' }),
  overview: () => request<Overview>('/api/v1/overview'),
  problems: () => request<{ items: Problem[] }>('/api/v1/problems'),
  acknowledgeProblem: (id: string, acknowledged: boolean) => request<void>(`/api/v1/problems/${id}/acknowledgement`, { method: acknowledged ? 'PUT' : 'DELETE' }),
  metrics: (id: string) => request<NodeMetrics>(`/api/v1/nodes/${id}/metrics`),
  workloads: (id: string) => request<{ items: ComposeProject[] }>(`/api/v1/nodes/${id}/workloads`),
  containers: (id: string) => request<{ items: ContainerRecord[] }>(`/api/v1/nodes/${id}/containers`),
  candidates: (state = 'PENDING') => request<{ items: ServiceCandidateRecord[] }>(`/api/v1/discovery?state=${encodeURIComponent(state)}`),
  candidate: (id: string) => request<ServiceCandidateRecord>(`/api/v1/service-candidates/${id}`),
	classifyCandidate: (id: string, input: { mode: 'new' | 'existing'; component_id: string; name: string; slug: string; kind: string; business_ids: string[] }) => request<ComponentRecord>(`/api/v1/discovery/${id}/add`, { method: 'POST', body: JSON.stringify(input) }),
	ignoreCandidate: (id: string) => request<ServiceCandidateRecord>(`/api/v1/discovery/${id}/ignore`, { method: 'POST' }),
	restoreCandidate: (id: string) => request<ServiceCandidateRecord>(`/api/v1/discovery/${id}/restore`, { method: 'POST' }),
  impact: (nodeID: string) => request<NodeImpact>(`/api/v1/nodes/${nodeID}/impact`),
  events: (nodeID: string) => request<{ items: ResourceEvent[] }>(`/api/v1/nodes/${nodeID}/events`),
  container: (id: string) => request<ContainerRecord>(`/api/v1/containers/${id}`),
  createNode: (input: NodeInput) => request<NodeRecord>('/api/v1/nodes', { method: 'POST', body: JSON.stringify(input) }),
  updateNode: (id: string, input: NodeInput) => request<NodeRecord>(`/api/v1/nodes/${id}`, { method: 'PATCH', body: JSON.stringify(input) }),
  deleteNode: (id: string, confirmProtected = false) => request<void>(`/api/v1/nodes/${id}${confirmProtected ? '?confirm_protected=true' : ''}`, { method: 'DELETE' }),
  issueToken: (id: string) => request<{ token: string }>(`/api/v1/nodes/${id}/token`, { method: 'POST' }),
  revokeToken: (id: string) => request<void>(`/api/v1/nodes/${id}/token`, { method: 'DELETE' }),
  upgradeAgent: (id: string) => request<{ target_version: string; status: string }>(`/api/v1/nodes/${id}/agent-upgrade`, { method: 'POST' }),
  refreshNodeReport: (id: string) => request<{ sampled_at: string }>(`/api/v1/nodes/${id}/refresh-report`, { method: 'POST' }),
}
