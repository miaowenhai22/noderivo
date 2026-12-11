<script setup lang="ts">
import { locale, displayMessage, t } from './i18n'
import { controllerText } from './controllerText'
import LanguageSwitch from './LanguageSwitch.vue'
import RecoveryEmail from "./RecoveryEmail.vue"
import PlatformMail from "./PlatformMail.vue"
import PublicAccountForm from './PublicAccountForm.vue'
import PortGroup from './PortGroup.vue'
import WorkspaceSwitcher from "./WorkspaceSwitcher.vue"
import PlatformWorkspaces from "./PlatformWorkspaces.vue"
import CLISetupGuide from "./CLISetupGuide.vue"
import WorkspaceSettingsPanel from "./WorkspaceSettingsPanel.vue"
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { api, setPageWorkspace, type BusinessRecord, type BusinessSystem, type ComponentCapabilityRecord, type ComponentRecord, type ComposeProject, type ConnectPlan, type ContainerRecord, type NodeInput, type NodeMetrics, type NodeRecord, type NodeRole, type Overview, type Port, type Problem, type ResourceEvent, type ServiceCandidateRecord, type TunnelAuditRecord, type UserIdentity, type WorkspaceAccess } from './api'

const minNavWidth = 152
const maxNavWidth = 288
function clampNavWidth(width: number) {
  return Math.max(minNavWidth, Math.min(maxNavWidth, width))
}
const navWidth = ref(176)
const navHidden = ref(false)
try {
  const width = Number(localStorage.getItem('noderivo.nav.width'))
  if (Number.isFinite(width) && width > 0) navWidth.value = clampNavWidth(width)
  navHidden.value = localStorage.getItem('noderivo.nav.hidden') === 'true'
} catch { /* Storage can be disabled by browser settings. */ }
function saveLayout() {
  try {
    localStorage.setItem('noderivo.nav.width', String(navWidth.value))
    localStorage.setItem('noderivo.nav.hidden', String(navHidden.value))
  } catch { /* The layout still works for this session. */ }
}
function toggleNav() {
  navHidden.value = !navHidden.value
  saveLayout()
}
function dragNav(event: PointerEvent) {
  const handle = event.currentTarget as HTMLElement
  if (handle.hasPointerCapture(event.pointerId)) navWidth.value = clampNavWidth(Math.round(event.clientX))
}
function stepNav(event: KeyboardEvent) {
  const widths: Record<string, number> = { ArrowLeft: navWidth.value - 16, ArrowRight: navWidth.value + 16, Home: minNavWidth, End: maxNavWidth }
  if (!(event.key in widths)) return
  event.preventDefault()
  navWidth.value = clampNavWidth(widths[event.key])
  saveLayout()
}
const accountMenu = ref<HTMLDetailsElement>()
function closeAccountMenu(event?: Event) {
  const menu = accountMenu.value
  if (menu?.open && (!event || !menu.contains(event.target as Node))) menu.open = false
}
onMounted(() => document.addEventListener('pointerdown', closeAccountMenu))
onUnmounted(() => document.removeEventListener('pointerdown', closeAccountMenu))

const accountOptions = ref({ signup: false, recovery: false })
const accountAction = ref<'signup' | 'reset' | ''>('')
const accountToken = ref('')
const accountNotice = ref('')
function readAccountRoute() {
  const match = /^#\/account\/(signup|reset)(?:\/([A-Za-z0-9_-]{43}))?$/.exec(location.hash)
  accountAction.value = (match?.[1] as 'signup' | 'reset') || ''
  accountToken.value = match?.[2] || ''
}
function closeAccountForm(notice = '', name = '') {
  history.replaceState(null, '', location.pathname + location.search)
  readAccountRoute()
  accountNotice.value = notice
  if (name) username.value = name
}
onMounted(() => {
  readAccountRoute()
  window.addEventListener('hashchange', readAccountRoute)
  void api.accountOptions().then(options => { accountOptions.value = options }).catch(() => {})
})
onUnmounted(() => window.removeEventListener('hashchange', readAccountRoute))
const authenticated = ref(false)
const checking = ref(true)
const busy = ref(false)
const error = ref('')
const errorView = ref('overview')
const resourceActionError = ref('')
const resourceActionView = ref('')
const username = ref('admin')
const password = ref('')
const identity = ref<UserIdentity | null>(null)
const recoveryStatus = ref<Awaited<ReturnType<typeof api.recoveryEmail>> | null>(null)
const recoveryStatusError = ref('')
async function loadRecoveryEmail() {
  const user = identity.value?.id
  if (!user) return
  try {
    const status = await api.recoveryEmail()
    if (identity.value?.id === user) { recoveryStatus.value = status; recoveryStatusError.value = '' }
  } catch (cause) {
    if (identity.value?.id !== user) return
    // Earlier controllers do not expose recovery email settings.
    recoveryStatusError.value = cause instanceof Error && 'status' in cause && cause.status === 404 ? '' : message(cause)
  }
}
watch(() => identity.value?.id, () => {
  recoveryStatus.value = null
  recoveryStatusError.value = ''
  void loadRecoveryEmail()
})
watch(() => identity.value?.workspace_id, id => setPageWorkspace(id || ''), {flush: 'sync'})
const workspaces = ref<WorkspaceAccess[]>([])
const selectedWorkspaceID = ref('')
const activeWorkspace = computed(() => workspaces.value.find((workspace) => workspace.id === identity.value?.workspace_id) || null)
const showSpaceContext = computed(() => !!activeWorkspace.value && (identity.value?.role === 'admin' || workspaces.value.length > 1))
const canManageWorkspace = computed(() => activeWorkspace.value?.role === 'owner')
const platformTab = ref<'spaces' | 'users' | 'mail'>('spaces')
const showCreateSpace = ref(false)
const accountUsers = ref<UserIdentity[]>([])
const accountEmails = reactive<Record<string, string>>({})
const accountAudits = ref<TunnelAuditRecord[]>([])
const newAccount = reactive({ username: '', email: '', password: '' })
const passwordForm = reactive({ current: '', next: '' })
const passkeys = ref<Array<{ id: string; name: string; created_at: string; last_used_at?: string }>>([])
const passkeyForm = reactive({ name: '', password: '' })
const passkeyBusy = ref(false)
const passkeyMessage = ref('')
const recoveryCodes = ref<string[]>([])
const recoveryForm = reactive({ password: '', code: '' })
const resetUserID = ref('')
const resetPasswordValue = ref('')
const nodes = ref<NodeRecord[]>([])
const businessSystems = ref<BusinessSystem[]>([])
const ingressQuery = ref('')
const nodeReturnView = ref<'servers' | 'ingress'>('servers')
const ingressSection = ref<HTMLElement | null>(null)
const ingressGroups = computed(() => {
  const query = ingressQuery.value.trim().toLowerCase()
  return businessSystems.value.filter(group => [
    group.name, ...group.domains, ...group.nodes.map(node => node.name), ...group.upstreams,
    ...group.entry_points.flatMap(entry => entry.redirects || []),
  ].some(value => value.toLowerCase().includes(query)))
})
const ingressEvidence = computed(() => {
  const byKey = new Map<string, NodeRecord['ingress_routes'][number]>()
  for (const node of nodes.value) {
    for (const route of node.ingress_routes || []) {
      for (const domain of route.domains) {
        const key = [route.source, route.key, domain.trim()].join(':')
        const previous = byKey.get(key)
        if (!previous || Date.parse(route.last_seen_at) > Date.parse(previous.last_seen_at)) byKey.set(key, route)
      }
    }
  }
  return byKey
})
const businesses = ref<BusinessRecord[]>([])
const candidates = ref<ServiceCandidateRecord[]>([])
const ignoredCandidates = ref<ServiceCandidateRecord[]>([])
const resources = ref<ComponentRecord[]>([])
const httpProfiles = ref<Record<string, boolean>>({})
const resourcePolicies = ref<Record<string, 'standard' | 'protected' | 'sensitive'>>({})
const resourceLoadError = ref('')
const overview = ref<Overview | null>(null)
const problems = ref<Problem[]>([])
const currentView = ref<'overview' | 'business' | 'business-detail' | 'resources' | 'component-detail' | 'servers' | 'ingress' | 'services' | 'issues' | 'platform' | 'workspaces' | 'settings' | 'server' | 'cli-approval'>('overview')
const cliGrantApproval = ref<{ request_id: string; resource_id: string; resource_name: string; policy: string; device_fingerprint: string; approved: boolean; expires_at: string } | null>(null)
const cliGrantError = ref('')
const cliGrantBusy = ref(false)
const detailTab = ref<'overview' | 'services' | 'containers' | 'impact' | 'history' | 'settings'>('overview')
const componentsByBusiness = computed(() => {
  const groups: Record<string, ComponentRecord[]> = Object.create(null)
  for (const resource of resources.value) {
    if (resource.hidden) continue
    for (const business of resource.businesses) (groups[business.slug] ??= []).push(resource)
  }
  return groups
})
const selectedBusiness = ref<BusinessRecord | null>(null)
const businessResourceQuery = ref('')
const selectedComponent = ref<ComponentRecord | null>(null)
const servicesLoading = ref(false)
const businessDialogOpen = ref(false)
const businessSaving = ref(false)
const businessForm = reactive({ slug: '', name: '', description: '' })
const editingBusinessSlug = ref('')
const resourceDialogOpen = ref(false)
const resourceSaving = ref(false)
const resourceForm = reactive({ id: '', name: '', slug: '', businessIDs: [] as string[] })
const resourceQuery = ref('')
const resourceBusinessFilter = ref('')
const resourceTypeFilter = ref('')
const resourceStatusFilter = ref('')
const resourceAccessFilter = ref<'all' | 'accessible' | 'unavailable'>('all')
const resourceAdvancedOpen = ref(false)
const filterTrigger = ref<HTMLButtonElement | null>(null)
const directoryNames = computed(() => ({ visible: t('可见资源'), hidden: t('已隐藏') } as const))
type ResourceDirectory = keyof typeof directoryNames.value
const directory = ref<ResourceDirectory>('visible')
const resourceMethod = ref<'' | 'web' | 'cli'>('')
const visibleResources = computed(() => resources.value.filter(item => !item.hidden))
const directories = computed(() => ({ visible: visibleResources.value, hidden: resources.value.filter(item => item.hidden) }))
const unnamedOnly = ref(false)
function unnamedPort(item: ComponentRecord) {
  return item.auto_discovered && item.kind === 'tcp' && !item.display_label?.trim()
}
const namingResource = ref<ComponentRecord | null>(null)
const displayLabel = ref('')
const labelError = ref('')
const savingLabel = ref(false)
function openNaming(resource: ComponentRecord) {
  namingResource.value = resource
  displayLabel.value = resource.display_label || ''
  labelError.value = ''
}
async function saveLabel() {
  const resource = namingResource.value
  if (!resource || savingLabel.value) return
  const label = displayLabel.value.trim()
  const session = reviewSession
  savingLabel.value = true
  try {
    const updated = await api.setResourceLabel(resource.id, label)
    if (session !== reviewSession) return
    if (selectedComponent.value?.id === resource.id) selectedComponent.value = updated
    await loadBusinessCatalog()
    if (session !== reviewSession) return
    namingResource.value = null
    if (!label && resource.display_label) {
      reviewNotices.value.unshift({ id: ++reviewNoticeID, text: t('已清除显示名，恢复默认名称。') })
    }
  } catch (e) { labelError.value = message(e) }
  finally { savingLabel.value = false }
}
const resourceFavoriteOnly = ref(false)
const resourcePickerOpen = ref(false)
const resourcePickerSaving = ref(false)
const resourcePickerQuery = ref('')
const resourcePickerIDs = ref<string[]>([])
const resourcePickerBusiness = ref<BusinessRecord | null>(null)
const discoveryViews = computed(() => ({ current: t('待确认'), history: t('历史发现'), ignored: t('已忽略') } as const))
const discoveryView = ref<keyof typeof discoveryViews.value>('current')
const discoveryQuery = ref('')
const discoveryClock = ref(Date.now())
const discoveryExpanded = ref<Record<string, boolean>>({})
const discoveryFull = ref<Record<string, boolean>>({})
const discoveryLists = computed(() => {
  const current: ServiceCandidateRecord[] = []
  const history: ServiceCandidateRecord[] = []
  for (const item of candidates.value) {
    const fresh = candidateIsCurrent(item, discoveryClock.value)
    if (fresh) current.push(item)
    else history.push(item)
  }
  return { current, history, ignored: ignoredCandidates.value }
})
const discoveryCounts = computed(() => ({
  current: discoveryLists.value.current.length,
  history: discoveryLists.value.history.length,
  ignored: discoveryLists.value.ignored.length,
}))
const batchDevice = ref('')
const selectedRows = ref<string[]>([])
const pendingReview = reactive(new Set<string>())
const confirmingBatch = ref(false)
const reviewNotices = ref<Array<{ id: number; text: string; undo?: string }>>([])
const reviewHistoryOpen = ref(false)
watch(() => reviewNotices.value.length, count => { if (count < 2) reviewHistoryOpen.value = false })
let reviewNoticeID = 0
let reviewSession = 0
let batchEdit = 0
const workspaceSwitching = ref(false)
const discoveryDevices = computed(() => {
  type Device = { id: string; name: string; candidates: ServiceCandidateRecord[] }
  const query = discoveryQuery.value.trim().toLowerCase()
  const matches = (terms: Array<string | null | undefined>) => !query || terms.some(term => term?.toLowerCase().includes(query))
  const devices = new Map<string, Device>()
  function group(id: string, name: string) {
    let device = devices.get(id)
    if (!device) {
      device = { id, name, candidates: [] }
      devices.set(id, device)
    }
    return device
  }
  for (const item of discoveryLists.value[discoveryView.value]) {
    if (matches([item.node_name, item.node_provider, item.suggested_name, item.type, item.endpoint_host, item.internal_host, String(item.endpoint_port)])) {
      group(item.node_id || 'unknown', item.node_name || t('位置未确认')).candidates.push(item)
    }
  }
  return [...devices.values()].sort((a, b) => a.name.localeCompare(b.name)).map(device => {
    device.candidates.sort((a, b) => Date.parse(b.last_seen_at) - Date.parse(a.last_seen_at) || a.id.localeCompare(b.id))
    const count = device.candidates.length
    const full = Boolean(query || discoveryFull.value[device.id] || batchDevice.value === device.id)
    return { ...device, count, candidates: full ? device.candidates : device.candidates.slice(0, 2) }
  })
})
function discoveryDeviceOpen(id: string) {
  return discoveryExpanded.value[id] ?? (discoveryView.value === 'current' || Boolean(discoveryQuery.value.trim()))
}
watch([discoveryView, discoveryQuery], () => {
  discoveryExpanded.value = {}
  discoveryFull.value = {}
})
const classificationCandidate = ref<ServiceCandidateRecord | null>(null)
const classificationSaving = ref(false)
const classificationForm = reactive({ mode: 'new' as 'new' | 'existing', componentID: '', name: '', slug: '', kind: 'postgres', businessIDs: [] as string[] })
const editingID = ref<string | null>(null)
const nodeDialogOpen = ref(false)
const onboardingStep = ref<'form' | 'install' | 'waiting' | 'online'>('form')
const setupNodeID = ref('')
const revealedToken = ref('')
const tokenNodeName = ref('')
const tokenCopied = ref(false)
const commandCopied = ref(false)
const detailNode = ref<NodeRecord | null>(null)
const pageTitle = computed(() => {
  if (!identity.value?.workspace_id && !['platform','settings'].includes(currentView.value)) return t('尚未加入工作空间')
  const titles = {
    overview: t('概览'), resources: t('资源'), business: t('业务'), servers: t('基础设施'), ingress: t('对外入口'),
    services: t('候选服务'), issues: t('需要关注'), platform: t('平台管理'), workspaces: t('空间设置'), settings: t('账户与安全'),
    'cli-approval': t('批准 CLI 资源连接'), 'business-detail': selectedBusiness.value?.name || t('业务详情'),
    'component-detail': selectedComponent.value ? resourceDisplayName(selectedComponent.value) : t('资源详情'),
    server: detailNode.value?.name || t('机器详情'),
  }
  return titles[currentView.value]
})

const detailMetrics = ref<NodeMetrics | null>(null)
const detailProjects = ref<ComposeProject[]>([])
const detailContainers = ref<ContainerRecord[]>([])
const detailEvents = ref<ResourceEvent[]>([])
const selectedContainer = ref<ContainerRecord | null>(null)
const connectPlan = ref<ConnectPlan | null>(null)
const connectChoice = ref<{ business: BusinessRecord | null; component: ComponentRecord; capability: ComponentCapabilityRecord; placements: ComponentRecord['placements'] } | null>(null)
const resourceDetailNodeID = ref('')
const connectCopyError = ref('')
const connectCopied = ref(false)
const inventoryCopied = ref('')
const detailLoading = ref(false)
const reportRefreshing = ref(false)
const reportRefreshMessage = ref('')
const reportRefreshError = ref(false)
const upgradingNodeID = ref('')
const newManualRole = ref('')
const nodeQuery = ref('')
const nodeFilter = ref('all')
const form = reactive<NodeInput>({ name: '', ip_address: null, provider: null, region: null, environment: null, purpose: null, owner: null, criticality: 'NORMAL', protection_mode: 'AUTO', manual_roles: [], role_overrides: {} })
const serverURL = window.location.origin
const installCommand = computed(() => `curl -fsSL ${serverURL}/install-agent.sh -o /tmp/install-agent.sh && sh /tmp/install-agent.sh --server ${serverURL}`)
const setupNode = computed(() => nodes.value.find((node) => node.id === setupNodeID.value) || null)
const filteredNodes = computed(() => nodes.value.filter((node) => {
  const query = nodeQuery.value.trim().toLowerCase()
  const matchesQuery = !query || [node.name, node.id, node.hostname, node.ip_address, node.local_network.primary_address?.address, node.observed_source?.address, ...node.local_network.interfaces.flatMap((item) => item.addresses.map((address) => address.address)), node.purpose, suggestedPurpose(node), ...node.roles.map(roleLabel), ...node.hosting.map((item) => item.name), ...(node.ingress_routes || []).flatMap((route) => route.domains)].some((value) => value?.toLowerCase().includes(query))
  const matchesFilter = nodeFilter.value === 'all' || (nodeFilter.value === 'protected' ? node.effective_protected : nodeFilter.value === 'upgrade' ? node.agent_upgrade_available : node.roles.some((role) => role.key === nodeFilter.value && role.state !== 'hidden'))
  return matchesQuery && matchesFilter
}))
const businessPreviewSize = 2
const businessCatalogQuery = ref('')
const expandedBusinesses = reactive(new Set<string>())
watch(() => identity.value?.workspace_id, () => { businessCatalogQuery.value = ''; expandedBusinesses.clear() })
function businessResourceIssue(resource: ComponentRecord) {
  return ['OFFLINE', 'UNREACHABLE', 'DEGRADED', 'STOPPED'].includes(resourceStatus(resource)) || resource.discovery_state === 'MISSING'
}
const businessCatalog = computed(() => {
  const query = businessCatalogQuery.value.trim().toLowerCase()
  return businesses.value.flatMap(business => {
    const resources = componentsByBusiness.value[business.slug] || []
    const matchesBusiness = [business.name, business.slug, business.description].some(value => value?.toLowerCase().includes(query))
    const matches = !query || matchesBusiness ? [...resources] : resources.filter(resource =>
      resourceSearchTerms(resource).some(term => term.toLowerCase().includes(query)))
    if (query && !matchesBusiness && !matches.length) return []
    matches.sort((a, b) => Number(businessResourceIssue(b)) - Number(businessResourceIssue(a))
      || Number(b.favorite) - Number(a.favorite)
      || Number(Boolean(b.display_label)) - Number(Boolean(a.display_label))
      || resourceDisplayName(a).localeCompare(resourceDisplayName(b), locale.value)
      || (a.tcp_port ?? 0) - (b.tcp_port ?? 0))
    const deviceCount = new Set(resources.flatMap(item => item.placements.map(p => p.node_id).filter(Boolean))).size
    const expanded = expandedBusinesses.has(business.id)
    return [{ business, count: resources.length, deviceCount, issueCount: resources.filter(businessResourceIssue).length,
      rows: expanded || (query && !matchesBusiness) ? matches : matches.slice(0, businessPreviewSize),
      canExpand: matchesBusiness && matches.length > businessPreviewSize, expanded }]
  })
})
const selectedBusinessResources = computed(() => {
  if (!selectedBusiness.value) return []
  const query = businessResourceQuery.value.trim().toLowerCase()
  return (componentsByBusiness.value[selectedBusiness.value.slug] || []).filter((resource) => !query || resourceSearchTerms(resource).some((term) => term.toLowerCase().includes(query)))
})
const emptyWorkspace = computed(() => overview.value?.nodes === 0)
const currentCandidateCount = computed(() => discoveryLists.value.current.length)
const favoriteResources = computed(() => visibleResources.value.filter((resource) => resource.favorite).sort((a, b) => Number(Boolean(resourcePrimaryAction(b))) - Number(Boolean(resourcePrimaryAction(a)))))
const pendingProblems = computed(() => problems.value)
watch(error, (value) => { if (value) errorView.value = currentView.value }, { flush: 'sync' })
watch(() => identity.value?.workspace_id, () => { discoveryView.value = 'current'; discoveryQuery.value = ''; discoveryExpanded.value = {}; discoveryFull.value = {}; ingressQuery.value = ''; namingResource.value = null; directory.value = 'visible'; resourceAdvancedOpen.value = false; clearResourceFilters() })
watch(currentView, () => { namingResource.value = null; resourceActionError.value = '' }, { flush: 'sync' })
const filteredResources = computed(() => directories.value[directory.value].filter((resource) => {
  const query = resourceQuery.value.trim().toLowerCase()
  return (!unnamedOnly.value || unnamedPort(resource)) && (!resourceFavoriteOnly.value || resource.favorite)
    && (!query || resourceSearchTerms(resource).some((value) => value.toLowerCase().includes(query)))
    && (!resourceBusinessFilter.value || (resourceBusinessFilter.value === 'unassigned' ? !resource.businesses.length : resource.businesses.some((business) => business.id === resourceBusinessFilter.value)))
    && (!resourceTypeFilter.value || resource.kind === resourceTypeFilter.value)
    && (!resourceStatusFilter.value || resourceStatus(resource) === resourceStatusFilter.value)
    && (resourceMethod.value !== 'web' || resourcePrimaryAction(resource) === 'web')
    && (resourceMethod.value !== 'cli' || resource.available_actions.some(action => ['ssh', 'postgres', 'tcp'].includes(action)))
    && (resourceAccessFilter.value === 'all' || (resourceAccessFilter.value === 'accessible') === Boolean(resourcePrimaryAction(resource)))
}))
const resourceGroups = computed(() => {
  const grouped = new Map<string, { key: string; title: string; items: ComponentRecord[] }>()
  for (const resource of filteredResources.value) {
    const nodeIDs = [...new Set(resource.placements.map((placement) => placement.node_id).filter(Boolean))]
    const key = nodeIDs.length === 1 ? `node:${nodeIDs[0]}` : nodeIDs.length > 1 ? 'multiple' : 'unknown'
    const node = nodes.value.find((item) => item.id === nodeIDs[0])
    const title = key === 'multiple' ? t('跨主机资源') : key === 'unknown' ? t('位置未确认') : `${node?.name || resource.placements[0]?.node_name || t('未知主机')}${node?.environment ? ' · ' + environmentLabel(node.environment) : ''}`
    if (!grouped.has(key)) grouped.set(key, { key, title, items: [] })
    grouped.get(key)!.items.push(resource)
  }
  const groupRank = (key: string) => key === 'multiple' ? 1 : key === 'unknown' ? 2 : 0
  return [...grouped.values()].sort((a, b) => groupRank(a.key) - groupRank(b.key) || a.title.localeCompare(b.title)).map((group) => ({ ...group, items: group.items.sort((a, b) => Number(Boolean(resourcePrimaryAction(b))) - Number(Boolean(resourcePrimaryAction(a))) || Number(b.favorite) - Number(a.favorite) || resourceDisplayName(a).localeCompare(resourceDisplayName(b), locale.value)) }))
})
function hostListenerScope(item: ComponentRecord) {
  const placement = item.placements[0]
  if (item.kind !== 'tcp' || item.placements.length !== 1 || !placement.node_id ||
      placement.runtime_type !== 'systemd' || !placement.runtime_ref?.startsWith('socket:')) return ''
  const address = item.listen_address
  if (address === '0.0.0.0' || address === '::') return t('所有接口')
  if (address === '::1' || address?.startsWith('127.')) return t('本机回环')
  return address ? t('指定地址') : t('地址未记录')
}
function hostListenerContext(item: ComponentRecord) {
  const scope = hostListenerScope(item)
  return scope && !item.needs_review ? reviewEndpoint(item) + ' · ' + scope : scope
}
function portGroupIdentity(item: ComponentRecord) {
  const placement = item.placements[0]
  const scope = hostListenerScope(item)
  if (scope) return { key: JSON.stringify([placement.node_id, 'host']), name: t('宿主机监听'), host: true }
  if (item.auto_discovered && item.kind === 'tcp' && item.placements.length === 1 &&
      placement.runtime_type === 'docker' && placement.node_id && placement.runtime_ref) {
    return { key: JSON.stringify([placement.node_id, 'docker', placement.runtime_ref]),
      name: item.container_name || item.compose_service || placement.runtime_ref, host: false }
  }
}
function portTotals(items: ComponentRecord[]) {
  const totals = new Map<string, number>()
  for (const item of items) {
    const group = portGroupIdentity(item)
    if (group) totals.set(group.key, (totals.get(group.key) || 0) + 1)
  }
  return totals
}
function groupPorts(items: ComponentRecord[], totals?: Map<string, number>) {
  const groups = new Map<string, { key: string; name: string; host: boolean; total: number; items: ComponentRecord[] }>()
  for (const item of items) {
    const identity = portGroupIdentity(item) || { key: item.id, name: '', host: false }
    let group = groups.get(identity.key)
    if (!group) {
      group = { ...identity, total: 0, items: [] }
      groups.set(identity.key, group)
    }
    group.items.push(item)
    group.total = totals?.get(group.key) ?? group.items.length
  }
  for (const group of groups.values()) {
    if (group.items.length > 1) group.items.sort((a, b) => (a.tcp_port ?? Infinity) - (b.tcp_port ?? Infinity)
      || (a.listen_address || '').localeCompare(b.listen_address || '') || a.id.localeCompare(b.id))
  }
  return [...groups.values()]
}
const directoryPortTotals = computed(() => portTotals(directories.value[directory.value]))
const resourceDevices = computed(() => resourceGroups.value.map(group => ({
  ...group, groups: groupPorts(group.items, directoryPortTotals.value),
})))
const expandedReviewDevices = ref<Record<string, boolean>>({})
const fullReviewDevices = ref<Record<string, boolean>>({})
function reviewEndpoint(resource: ComponentRecord) {
  const address = resource.listen_address || ''
  if (!resource.tcp_port) return address || resource.name
  if (!address) return `TCP ${resource.tcp_port}`
  return `${address.includes(':') ? '[' + address + ']' : address}:${resource.tcp_port}`
}
function reviewDeviceOpen(key: string) {
  return expandedReviewDevices.value[key] ?? true
}
watch(() => identity.value?.workspace_id, () => {
  expandedReviewDevices.value = {}
  fullReviewDevices.value = {}
})
const resourceAdvancedLabels = computed(() => [
  { key: 'unnamed', label: unnamedOnly.value ? t('未命名自动端口') : '' },
  { key: 'type', label: resourceTypeFilter.value ? t('类型：{0}', resourceTypeFilter.value === 'postgres' ? 'PostgreSQL' : resourceTypeFilter.value.toUpperCase()) : '' },
  { key: 'business', label: resourceBusinessFilter.value ? t('业务：{0}', resourceBusinessFilter.value === 'unassigned' ? t('未归属') : businesses.value.find((business) => business.id === resourceBusinessFilter.value)?.name || t('已选业务')) : '' },
  { key: 'status', label: resourceStatusFilter.value ? t('状态：{0}', resourceStatusValueLabel(resourceStatusFilter.value)) : '' },
  { key: 'availability', label: resourceAccessFilter.value === 'accessible' ? t('有连接操作') : resourceAccessFilter.value === 'unavailable' ? t('无连接操作') : '' },
  { key: 'method', label: resourceMethod.value === 'web' ? t('网页已启用') : resourceMethod.value === 'cli' ? t('CLI 接入') : '' },
].filter((item) => item.label))
const resourceAdvancedCount = computed(() => resourceAdvancedLabels.value.length)
const activeLabels = computed(() => [
  ...resourceAdvancedLabels.value,
  { key: 'query', label: resourceQuery.value.trim() },
  { key: 'favorite', label: resourceFavoriteOnly.value ? t('空间常用') : '' },
].filter(item => item.label))
watch([resourceQuery, unnamedOnly, resourceFavoriteOnly, resourceMethod, resourceAccessFilter, resourceTypeFilter, resourceBusinessFilter, resourceStatusFilter], () => { expandedReviewDevices.value = {} })
function clearResourceFilter(key: string) {
  if (key === 'unnamed') unnamedOnly.value = false
  if (key === 'type') resourceTypeFilter.value = ''
  if (key === 'business') resourceBusinessFilter.value = ''
  if (key === 'status') resourceStatusFilter.value = ''
  if (key === 'method') resourceMethod.value = ''
  if (key === 'availability') resourceAccessFilter.value = 'all'
  if (key === 'query') resourceQuery.value = ''
  if (key === 'favorite') resourceFavoriteOnly.value = false
}
function clearResourceFilters() {
  for (const filter of activeLabels.value) clearResourceFilter(filter.key)
  resourceQuery.value = ''
}
const resourcePickerOptions = computed(() => {
  const query = resourcePickerQuery.value.trim().toLowerCase()
  return resources.value.filter((resource) => !resource.hidden && (!query || resourceSearchTerms(resource).some((value) => value.toLowerCase().includes(query))))
})
const detailResources = computed(() => detailNode.value ? resources.value.filter((resource) => !resource.hidden && resource.placements.some((placement) => placement.node_id === detailNode.value?.id)) : [])
const detailPortGroups = computed(() => groupPorts(detailResources.value))
const machineResourceFilter = reactive({ query: '', type: '', status: '' })
const machineContainerFilter = reactive({ query: '', project: '', status: '' })
function clearMachineResources() { Object.assign(machineResourceFilter, { query: '', type: '', status: '' }) }
function clearMachineContainers() { Object.assign(machineContainerFilter, { query: '', project: '', status: '' }) }
watch([() => detailNode.value?.id, () => identity.value?.workspace_id], () => {
  clearMachineResources()
  clearMachineContainers()
})
const machineResourceTypes = computed(() => [...new Set(detailResources.value.map(resourceTypeKey))].sort())
const machineResourceStatuses = computed(() => [...new Set(detailResources.value.map(resourceStatus))].sort())
const matchingMachineResources = computed(() => {
  const { type, status, query } = machineResourceFilter
  const term = query.trim().toLowerCase()
  return detailResources.value.filter(item =>
    (!type || resourceTypeKey(item) === type) && (!status || resourceStatus(item) === status)
    && (!term || resourceSearchTerms(item).some(value => value.toLowerCase().includes(term))))
})
const matchingMachineGroups = computed(() => groupPorts(matchingMachineResources.value, portTotals(detailResources.value)))
function containerState(item: ContainerRecord) { return item.stale ? '数据过期' : item.state || '未知' }
const machineContainerStates = computed(() => [...new Set(detailContainers.value.map(containerState))].sort())
const machineProjects = computed(() => [...new Set(detailContainers.value.map(item => item.compose_project || ''))].sort())
const matchingMachineContainers = computed(() => {
  const { project, status, query } = machineContainerFilter
  const term = query.trim().toLowerCase()
  return detailContainers.value.filter(item =>
    (!project || project === (item.compose_project ? 'project:' + item.compose_project : 'standalone'))
    && (!status || status === containerState(item))
    && (!term || [item.name, item.container_id, item.image, item.compose_project, item.compose_service,
      ...(item.ports || []).map(formatPort)].some(value => value?.toLowerCase().includes(term))))
})

const nodeListeners = computed(() => detailResources.value.filter(r => r.placements.some(p => p.node_id === detailNode.value?.id && p.runtime_ref?.startsWith('socket:'))).sort((a, b) => (a.tcp_port ?? Infinity) - (b.tcp_port ?? Infinity)))

const containerEndpoints = computed(() => selectedContainer.value ? resources.value.filter((resource) => !resource.hidden && resource.tcp_port && resource.placements.some((placement) => placement.node_id === detailNode.value?.id && placement.runtime_ref === selectedContainer.value?.container_id)) : [])
const componentOptions = computed(() => {
	return resources.value.filter((component) => !classificationCandidate.value || component.kind === classificationCandidate.value.type)
})
const selectedClassificationComponent = computed(() => componentOptions.value.find((component) => component.id === classificationForm.componentID) || null)
let refreshTimer: number | undefined

async function loadNodes() {
  if (!identity.value?.workspace_id) return
  discoveryClock.value = Date.now()
  try {
    const [nodeResult, overviewResult, problemResult] = await Promise.all([api.nodes(), api.overview(), api.problems()])
    nodes.value = nodeResult.items; businessSystems.value = nodeResult.business_systems || []; overview.value = overviewResult; problems.value = problemResult.items
    if (detailNode.value) detailNode.value = nodes.value.find((node) => node.id === detailNode.value?.id) || detailNode.value
    if (onboardingStep.value === 'waiting' && setupNode.value?.status === 'ONLINE') onboardingStep.value = 'online'
  }
  catch (e) { error.value = message(e) }
}

// Reapply writes acknowledged while a catalog snapshot was being fetched.
let catalogPatches: Array<() => void> | null = null
async function loadBusinessCatalog() {
  if (!identity.value?.workspace_id) return
  const patches: Array<() => void> = []
  catalogPatches = patches
  const workspace = identity.value?.workspace_id
  const isCurrent = () => catalogPatches === patches && identity.value?.workspace_id === workspace
  servicesLoading.value = true
  resourceLoadError.value = ''
  try {
    const [businessResult, resourceResult, candidateResult, ignoredResult, profileResult] = await Promise.all([api.businesses(), api.resources('?include_hidden=true'), api.candidates(), api.candidates('IGNORED'), api.resourceHTTPProfiles()])
    if (!isCurrent()) return
    businesses.value = businessResult.items
    resources.value = resourceResult.items
    httpProfiles.value = Object.fromEntries(profileResult.map((profile) => [profile.resource_id, profile.enabled]))
    candidates.value = candidateResult.items
    ignoredCandidates.value = ignoredResult.items
    for (const patch of patches) patch()
  } catch (e) { if (isCurrent()) resourceLoadError.value = message(e) }
  finally { if (catalogPatches === patches) { catalogPatches = null; servicesLoading.value = false } }
}

function navigate(view: 'overview' | 'business' | 'resources' | 'servers' | 'ingress' | 'services' | 'issues' | 'platform' | 'workspaces' | 'settings', updateRoute = true) {
  error.value = ''
  if (view !== 'settings') recoveryCodes.value = []
  currentView.value = view
  detailNode.value = null
  selectedBusiness.value = null
  selectedComponent.value = null
  resourceDetailNodeID.value = ''
  connectPlan.value = null
  if (view === 'platform' && identity.value?.role === 'admin') void refreshAccounts().catch(e => { error.value = message(e) })
  const route = `#/${view}`
  if (updateRoute && window.location.hash !== route) window.history.pushState(null, '', route)
  if (['overview','business','resources','services'].includes(view)) void loadBusinessCatalog()
}

function openCandidates(tab: keyof typeof discoveryViews.value) {
  discoveryQuery.value = ''
  discoveryView.value = tab
  navigate('services', false)
  const hash = '#/resources?candidates=' + tab
  if (window.location.hash !== hash) window.history.pushState(null, '', hash)
}

function showBusiness(business: BusinessRecord) {
  selectedBusiness.value = business
  businessResourceQuery.value = ''
  selectedComponent.value = null
  currentView.value = 'business-detail'
  window.history.pushState(null, '', `#/businesses/${business.slug}`)
}

function showComponent(business: BusinessRecord, component: ComponentRecord) {
  selectedBusiness.value = business
  selectedComponent.value = component
  resourceDetailNodeID.value = ''
  currentView.value = 'component-detail'
  window.history.pushState(null, '', `#/businesses/${business.slug}/components/${component.slug}`)
  void loadResourcePolicy(component.id)
}

function showResource(component: ComponentRecord, business: BusinessRecord | null = null, nodeID = '') {
  selectedBusiness.value = business
  selectedComponent.value = component
  resourceDetailNodeID.value = nodeID
  currentView.value = 'component-detail'
  window.history.pushState(null, '', `#/resources/${component.id}`)
  void loadResourcePolicy(component.id)
}

async function loadResourcePolicy(id: string) {
  try { resourcePolicies.value[id] = (await api.resourceAccessPolicy(id)).level }
  catch (e) { resourceActionView.value = 'component-detail'; resourceActionError.value = message(e) }
}

async function changeResourcePolicy(id: string, level: 'standard' | 'protected' | 'sensitive') {
  const before = resourcePolicies.value[id] || 'standard'
  if (level === before) return
  try {
    await verifyPasskey()
    resourcePolicies.value[id] = (await api.setResourceAccessPolicy(id, level)).level
  } catch (e) { resourcePolicies.value[id] = before; resourceActionView.value = 'component-detail'; resourceActionError.value = message(e) }
}
function onResourcePolicyChange(id: string, event: Event) {
  const select = event.target as HTMLSelectElement
  const level = select.value
  if (level === 'standard' || level === 'protected' || level === 'sensitive') void changeResourcePolicy(id, level).finally(() => { select.value = resourcePolicies.value[id] || 'standard' })
}

async function createAuthorizedWebSession(resourceID: string, path?: string) {
  try { return await api.createWebAccessSession(resourceID, path) }
  catch (e) {
    if ((e as { code?: string }).code !== 'step_up_required') throw e
    await verifyPasskey()
    return api.createWebAccessSession(resourceID, path)
  }
}

async function openCapability(business: BusinessRecord | null, component: ComponentRecord, capability: ComponentCapabilityRecord, nodeID = '', placementID = '') {
  const sourceView = currentView.value
  const placements = component.placements.filter((placement) => (placement.status === 'RUNNING' || placement.status === 'UNKNOWN') && (!nodeID || placement.node_id === nodeID) && (!placementID || placement.id === placementID))
  if (placements.length > 1) { connectChoice.value = { business, component, capability, placements }; return }
  if (placements.length === 0) { resourceActionError.value = nodeID ? t('当前服务器没有可连接的运行位置。') : t('当前资源没有可连接的运行位置。'); return }
  try { const plan = await api.connectResource(component.id, capability.type, business?.slug || '', placements[0].id, placements[0].node_id); if (currentView.value === sourceView) { connectChoice.value = null; connectPlan.value = plan; connectCopied.value = false; connectCopyError.value = '' } }
  catch (e) { if (currentView.value === sourceView) { resourceActionView.value = sourceView; resourceActionError.value = message(e) } }
}

function applyRoute() {
  if (!authenticated.value) return
  const grantMatch = /^#\/cli-grant\/([0-9a-f-]{36})$/.exec(window.location.hash)
  if (grantMatch) { void loadCLIGrantApproval(grantMatch[1]); return }
  const openMatch = /^#\/open\/([0-9a-f-]{36})(?:\?(.+))?$/.exec(window.location.hash)
  if (openMatch) {
    const path = new URLSearchParams(openMatch[2] || '').get('path') || '/'
    void openBookmarkedResource(openMatch[1], path)
    return
  }
  const candidateRoute = /^#\/resources\?candidates=(current|history|ignored)$/.exec(window.location.hash)
  if (candidateRoute || window.location.hash === '#/services') {
    const tab = candidateRoute?.[1]
    discoveryView.value = tab === 'history' || tab === 'ignored' ? tab : 'current'
    discoveryQuery.value = ''
    navigate('services', false)
    if (!candidateRoute) window.history.replaceState(null, '', '#/resources?candidates=current')
    return
  }
  const parts = window.location.hash.replace(/^#\/?/, '').split('/').filter(Boolean)
  if (parts[0] === 'businesses' && parts[1]) {
    const business = businesses.value.find((item) => item.slug === parts[1])
    if (!business) { navigate('business', false); return }
    if (parts[2] === 'components' && parts[3]) {
      const component = (componentsByBusiness.value[business.slug] || []).find((item) => item.slug === parts[3])
      if (component) { selectedBusiness.value = business; selectedComponent.value = component; resourceDetailNodeID.value = ''; currentView.value = 'component-detail'; return }
    }
    selectedBusiness.value = business; currentView.value = 'business-detail'; return
  }
  if (parts[0] === 'resources' && parts[1]) {
    const resource = resources.value.find((item) => item.id === parts[1] || item.slug === parts[1])
    if (resource) showResource(resource)
    else navigate('resources', false)
    return
  }
  if (parts[0] === 'servers' && parts[1]) {
    const node = nodes.value.find((item) => item.id === parts[1])
    if (node) void showDetail(node, false)
    else navigate('servers', false)
    return
  }
  const view = parts[0]
  navigate(view === 'overview' || view === 'business' || view === 'resources' || view === 'servers' || view === 'ingress' || view === 'services' || view === 'issues' || view === 'workspaces' || (view === 'platform' && identity.value?.role === 'admin') || view === 'settings' ? view : 'overview', false)
}

async function loadCLIGrantApproval(id: string) {
  currentView.value = 'cli-approval'; cliGrantError.value = ''; cliGrantApproval.value = null
  try { cliGrantApproval.value = await api.cliGrantApproval(id) }
  catch (e) { cliGrantError.value = message(e) }
}
async function approveCLIGrantInBrowser() {
  if (!cliGrantApproval.value || cliGrantBusy.value || cliGrantApproval.value.approved) return
  cliGrantBusy.value = true; cliGrantError.value = ''
  try { await verifyPasskey(); const result = await api.approveCLIGrant(cliGrantApproval.value.request_id); cliGrantApproval.value.approved = result.approved }
  catch (e) { cliGrantError.value = message(e) }
  finally { cliGrantBusy.value = false }
}

async function openBookmarkedResource(resourceID: string, path: string) {
  const resource = resources.value.find((item) => item.id === resourceID)
  if (!resource || !httpProfiles.value[resourceID]) {
    currentView.value = 'resources'
    resourceActionView.value = 'resources'
    resourceActionError.value = t('此 Resource 不存在、无权限或未启用 Web 访问。')
    return
  }
  try {
    const session = await createAuthorizedWebSession(resourceID, path)
    const form = document.createElement('form')
    form.method = 'POST'; form.action = new URL(session.handoff_path, session.access_url).href
    for (const [name, value] of Object.entries({ session_id: session.session_id, handoff_code: session.handoff_code })) {
      const input = document.createElement('input'); input.type = 'hidden'; input.name = name; input.value = value; form.appendChild(input)
    }
    document.body.appendChild(form); form.submit(); form.remove()
  } catch (e) {
    currentView.value = 'resources'
    resourceActionView.value = 'resources'
    resourceActionError.value = message(e)
  }
}

async function checkSession() {
  try { identity.value = await api.me(); authenticated.value = true; await loadWorkspaces(); await loadNodes(); await loadBusinessCatalog(); applyRoute() }
  catch { authenticated.value = false }
  finally { checking.value = false }
}

async function login() {
  busy.value = true; error.value = ''
  try { identity.value = (await api.login(username.value, password.value)).user; password.value = ''; authenticated.value = true; await loadWorkspaces(); await loadNodes(); await loadBusinessCatalog(); applyRoute() }
  catch (e) { error.value = message(e) }
  finally { busy.value = false }
}

async function logout() {
  resetReviewSession()
  try { await api.logout() } finally { recoveryCodes.value = []; recoveryForm.password = ''; recoveryForm.code = ''; authenticated.value = false; identity.value = null; workspaces.value = []; nodes.value = []; resetForm() }
}

async function loadWorkspaces() {
  const result = await api.workspaces()
  workspaces.value = result.items
  selectedWorkspaceID.value = result.active_workspace_id
}

function selectWorkspace() {
  if (selectedWorkspaceID.value !== 'create') { void switchWorkspace(); return }
  selectWorkspaceForCreation()
}
function selectWorkspaceForCreation() {
  selectedWorkspaceID.value = identity.value?.workspace_id || ''
  platformTab.value = 'spaces'
  showCreateSpace.value = true
  navigate('platform')
}
async function onSpaceDeleted(id: string) {
  if (identity.value?.workspace_id === id) {
    resetReviewSession()
    nodes.value = []; businesses.value = []; resources.value = []; candidates.value = []; ignoredCandidates.value = []
    overview.value = null; problems.value = []; businessSystems.value = []
    identity.value = await api.me()
    await Promise.all([loadNodes(), loadBusinessCatalog()])
  }
  await loadWorkspaces()
}
async function onSpaceCreated(id: string, owner: string) {
  showCreateSpace.value = false
  await loadWorkspaces()
  if (owner === identity.value?.id) { selectedWorkspaceID.value = id; await switchWorkspace() }
}
async function switchWorkspace() {
  if (!identity.value || !selectedWorkspaceID.value || selectedWorkspaceID.value === identity.value.workspace_id) return
  resetReviewSession()
  workspaceSwitching.value = true
  try {
    identity.value = (await api.switchWorkspace(selectedWorkspaceID.value)).user
    nodes.value = []; resources.value = []; businesses.value = []; selectedComponent.value = null; selectedBusiness.value = null
    await loadWorkspaces(); await loadNodes(); await loadBusinessCatalog(); navigate('overview')
  } catch (e) { selectedWorkspaceID.value = identity.value.workspace_id; error.value = message(e) }
  finally { workspaceSwitching.value = false }
}

function workspaceRenamed(id: string, name: string) {
  const workspace = workspaces.value.find(item => item.id === id)
  if (workspace) workspace.name = name
}

const keysError = ref('')
const auditsError = ref('')
const keysLoading = ref(false)
const auditsLoading = ref(false)
watch([currentView, () => identity.value?.id, () => identity.value?.workspace_id], ([view, user, space], _, onCleanup) => {
  let active = true
  onCleanup(() => { active = false })
  passkeys.value = []; accountAudits.value = []; recoveryCodes.value = []
  passkeyForm.name = passkeyForm.password = recoveryForm.password = recoveryForm.code = ''
  passwordForm.current = passwordForm.next = passkeyMessage.value = ''
  keysError.value = auditsError.value = ''
  if (view !== 'settings' || !user) return
  keysLoading.value = true
  void api.passkeys().then(result => { if (active) passkeys.value = result.items })
    .catch(e => { if (active) keysError.value = message(e) })
    .finally(() => { if (active) keysLoading.value = false })
  auditsLoading.value = Boolean(space)
  if (space) void api.audits().then(result => { if (active) accountAudits.value = result.items })
    .catch(e => { if (active) auditsError.value = message(e) })
    .finally(() => { if (active) auditsLoading.value = false })
})

function decodeWebAuthnBase64(value: string): ArrayBuffer {
  const bytes = atob(value.replace(/-/g, '+').replace(/_/g, '/'))
  return Uint8Array.from(bytes, (char) => char.charCodeAt(0)).buffer
}
function encodeWebAuthnBase64(value: ArrayBuffer): string {
  return btoa(String.fromCharCode(...new Uint8Array(value))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')
}
async function verifyPasskey(): Promise<void> {
  const ceremony = await api.beginPasskeyStepUp()
  const options = ceremony.options.publicKey
  const allowed = (options.allowCredentials as Array<{ id: string }> | undefined) || []
  const publicKey = { ...options, challenge: decodeWebAuthnBase64(options.challenge as string), allowCredentials: allowed.map((item) => ({ ...item, id: decodeWebAuthnBase64(item.id) })) } as unknown as PublicKeyCredentialRequestOptions
  const credential = await navigator.credentials.get({ publicKey }) as PublicKeyCredential | null
  if (!credential) throw new Error(t('Passkey 验证已取消。'))
  const response = credential.response as AuthenticatorAssertionResponse
  await api.finishPasskeyStepUp(ceremony.challenge_id, { id: credential.id, rawId: encodeWebAuthnBase64(credential.rawId), type: credential.type, response: { authenticatorData: encodeWebAuthnBase64(response.authenticatorData), clientDataJSON: encodeWebAuthnBase64(response.clientDataJSON), signature: encodeWebAuthnBase64(response.signature), userHandle: response.userHandle ? encodeWebAuthnBase64(response.userHandle) : null } })
}
async function addPasskey() {
  if (passkeyBusy.value) return
  passkeyBusy.value = true; passkeyMessage.value = ''
  try {
    if (passkeys.value.length) await verifyPasskey()
    const ceremony = await api.beginPasskeyRegistration(passkeyForm.name, passkeyForm.password)
    const options = ceremony.options.publicKey
    const user = options.user as { id: string }
    const excluded = (options.excludeCredentials as Array<{ id: string }> | undefined) || []
    const publicKey = { ...options, challenge: decodeWebAuthnBase64(options.challenge as string), user: { ...user, id: decodeWebAuthnBase64(user.id) }, excludeCredentials: excluded.map((item) => ({ ...item, id: decodeWebAuthnBase64(item.id) })) } as unknown as PublicKeyCredentialCreationOptions
    const credential = await navigator.credentials.create({ publicKey }) as PublicKeyCredential | null
    if (!credential) throw new Error(t('Passkey 注册已取消。'))
    const response = credential.response as AuthenticatorAttestationResponse
    const enrolled = await api.finishPasskeyRegistration(ceremony.challenge_id, { id: credential.id, rawId: encodeWebAuthnBase64(credential.rawId), type: credential.type, response: { attestationObject: encodeWebAuthnBase64(response.attestationObject), clientDataJSON: encodeWebAuthnBase64(response.clientDataJSON), transports: response.getTransports?.() || [] } })
    recoveryCodes.value = enrolled.recovery_codes || []
    passkeyForm.name = ''; passkeyForm.password = ''
    passkeys.value = (await api.passkeys()).items
    passkeyMessage.value = t('Passkey 已添加。')
  } catch (e) { passkeyMessage.value = message(e) }
  finally { passkeyBusy.value = false }
}
async function recoverPasskeys() {
  if (passkeyBusy.value || !window.confirm(t('使用恢复码将撤销此账户的所有 Passkey 和受保护连接。继续吗？'))) return
  passkeyBusy.value = true; passkeyMessage.value = ''
  try {
    await api.recoverPasskeys(recoveryForm.password, recoveryForm.code)
    recoveryForm.password = ''; recoveryForm.code = ''; recoveryCodes.value = []
    passkeys.value = []
    passkeyMessage.value = t('恢复完成。请立即注册新的 Passkey，之后才能访问受保护资源。')
  } catch (e) { passkeyMessage.value = message(e) }
  finally { passkeyBusy.value = false }
}
async function removePasskey(id: string) {
  if (passkeyBusy.value || !window.confirm(t('撤销此 Passkey？撤销后无法再用它完成敏感资源验证。'))) return
  passkeyBusy.value = true; passkeyMessage.value = ''
  try { await verifyPasskey(); await api.revokePasskey(id); passkeys.value = (await api.passkeys()).items; passkeyMessage.value = t('Passkey 已撤销。') }
  catch (e) { passkeyMessage.value = message(e) }
  finally { passkeyBusy.value = false }
}

async function refreshAccounts() {
	accountUsers.value = (await api.users()).items
	for (const user of accountUsers.value) accountEmails[user.id] = user.email || ''
}

async function createAccount() {
	try { await api.createUser(newAccount.username, newAccount.email, newAccount.password); newAccount.username = ''; newAccount.email = ''; newAccount.password = ''; await refreshAccounts() }
  catch (e) { error.value = message(e) }
}

async function saveAccountEmail(user: UserIdentity) {
	try { await api.setUserEmail(user.id, accountEmails[user.id] || ''); await refreshAccounts() }
	catch (e) { error.value = message(e) }
}

const freezeID = ref('')
const freezeReason = ref('')
async function toggleAccount(user: UserIdentity, emergency = false) {
  try {
    await api.setUserStatus(user.id, user.status === 'active' ? 'disabled' : 'active', emergency ? freezeReason.value.trim() : undefined)
    freezeID.value = freezeReason.value = ''
    await refreshAccounts()
  } catch (e) {
    if (user.status === 'active' && (e as {code?:string}).code === 'workspace_conflict') { freezeID.value = user.id; freezeReason.value = '' }
    error.value = message(e)
  }
}

async function resetAccountPassword() {
  try { await api.resetUserPassword(resetUserID.value, resetPasswordValue.value); resetUserID.value = ''; resetPasswordValue.value = ''; await refreshAccounts() }
  catch (e) { error.value = message(e) }
}

async function changeOwnPassword() {
  try { await api.changePassword(passwordForm.current, passwordForm.next); passwordForm.current = ''; passwordForm.next = ''; authenticated.value = false; identity.value = null; nodes.value = [] }
  catch (e) { error.value = message(e) }
}

function edit(node: NodeRecord) {
  editingID.value = node.id
  Object.assign(form, nodeInput(node))
  onboardingStep.value = 'form'
  nodeDialogOpen.value = true
}

function resetForm() {
  editingID.value = null
  Object.assign(form, { name: '', ip_address: null, provider: null, region: null, environment: null, purpose: null, owner: null, criticality: 'NORMAL', protection_mode: 'AUTO', manual_roles: [], role_overrides: {} })
}

function openAddServer() {
  resetForm()
  setupNodeID.value = ''
  closeToken()
  commandCopied.value = false
  onboardingStep.value = 'form'
  nodeDialogOpen.value = true
}

function closeNodeDialog(force = false) {
  if (!force && !editingID.value && revealedToken.value && onboardingStep.value !== 'online' && !window.confirm(t('关闭后无法再次查看当前 Token。确认已经保存了吗？'))) return
  nodeDialogOpen.value = false
  resetForm()
  setupNodeID.value = ''
  closeToken()
  commandCopied.value = false
  onboardingStep.value = 'form'
}

function payload(): NodeInput {
  return { name: form.name, ip_address: emptyToNull(form.ip_address), provider: emptyToNull(form.provider), region: emptyToNull(form.region), environment: form.environment || null, purpose: emptyToNull(form.purpose || null), owner: emptyToNull(form.owner || null), criticality: form.criticality || 'NORMAL', protection_mode: form.protection_mode || 'AUTO', manual_roles: form.manual_roles || [], role_overrides: form.role_overrides || {} }
}

function nodeInput(node: NodeRecord): NodeInput {
  return { name: node.name, ip_address: node.ip_address, provider: node.provider, region: node.region, ssh_host_alias: node.ssh_host_alias, environment: node.environment, purpose: node.purpose, owner: node.owner, criticality: node.criticality, protection_mode: node.protection_mode, manual_roles: [...node.manual_roles], role_overrides: { ...node.role_overrides } }
}

async function setRoleState(node: NodeRecord, key: string, state: 'confirmed' | 'hidden') {
  const input = nodeInput(node)
  input.role_overrides = { ...input.role_overrides, [key]: state }
  try { detailNode.value = await api.updateNode(node.id, input); await loadNodes() }
  catch (e) { error.value = message(e) }
}

async function addManualRole(node: NodeRecord) {
  const role = newManualRole.value.trim()
  if (!role || node.manual_roles.includes(role)) return
  const input = nodeInput(node); input.manual_roles = [...node.manual_roles, role]
  try { detailNode.value = await api.updateNode(node.id, input); newManualRole.value = ''; await loadNodes() }
  catch (e) { error.value = message(e) }
}

async function removeManualRole(node: NodeRecord, role: string) {
  const input = nodeInput(node); input.manual_roles = node.manual_roles.filter((item) => item !== role)
  try { detailNode.value = await api.updateNode(node.id, input); await loadNodes() }
  catch (e) { error.value = message(e) }
}

async function saveNode() {
  busy.value = true; error.value = ''
  try {
    if (editingID.value) {
      await api.updateNode(editingID.value, payload())
      closeNodeDialog(true)
    } else {
      const created = await api.createNode(payload())
      setupNodeID.value = created.id
      try {
        const issued = await api.issueToken(created.id)
        revealToken(created.name, issued.token)
      } catch (e) {
        closeNodeDialog(true)
        await loadNodes()
        error.value = t('服务器已创建，但 Token 签发失败：{0}。请使用“重新签发 Token”。', message(e))
        return
      }
      onboardingStep.value = 'install'
      resetForm()
    }
    await loadNodes()
  } catch (e) { error.value = message(e) }
  finally { busy.value = false }
}

function waitForAgent() {
  onboardingStep.value = setupNode.value?.status === 'ONLINE' ? 'online' : 'waiting'
  void loadNodes()
}

async function viewConnectedNode() {
  const node = setupNode.value
  closeNodeDialog(true)
  if (node) await showDetail(node)
}

async function removeNode(node: NodeRecord) {
  if (node.effective_protected) {
    const confirmation = window.prompt(t('{0} 已受保护，当前承载 {1} 项资源。\n\n此操作只删除 Noderivo 中的管理记录，不会停止服务器或业务。\n\n请输入节点名称确认：', node.name, node.hosting.length))
    if (confirmation !== node.name) return
  } else if (!window.confirm(t('从 Noderivo 中移除 {0}？这不会停止服务器上的 Agent、容器或业务服务。', node.name))) return
  const deletingSelectedNode = detailNode.value?.id === node.id
  try {
    await api.deleteNode(node.id, node.effective_protected)
    await loadNodes()
    if (deletingSelectedNode) navigate('servers')
  }
  catch (e) { error.value = message(e) }
}

async function issueToken(node: NodeRecord) {
  if (!window.confirm(t('为 {0} 签发新 Token？已有 Token 会立即失效。', node.name))) return
  try {
    revealToken(node.name, (await api.issueToken(node.id)).token)
    setupNodeID.value = node.id
    onboardingStep.value = 'install'
    nodeDialogOpen.value = true
  }
  catch (e) { error.value = message(e) }
}

async function continueInstall(node: NodeRecord) {
  await issueToken(node)
}

async function revokeToken(node: NodeRecord) {
  if (!window.confirm(t('撤销 {0} 当前的 Agent Token？', node.name))) return
  try { await api.revokeToken(node.id) }
  catch (e) { error.value = message(e) }
}

async function upgradeAgent(node: NodeRecord) {
  if (!window.confirm(t('将 {0} 的 Agent 升级到 {1}？升级会重启 Agent，正在使用的 Noderivo 连接会中断。', node.name, node.latest_agent_version))) return
  upgradingNodeID.value = node.id; error.value = ''
  try {
    await api.upgradeAgent(node.id)
    await loadNodes()
  } catch (e) { error.value = message(e) }
  finally { upgradingNodeID.value = '' }
}

async function showDetail(node: NodeRecord, updateRoute = true) {
  if (currentView.value !== 'server') nodeReturnView.value = currentView.value === 'ingress' ? 'ingress' : 'servers'
  if (updateRoute) reportRefreshMessage.value = ''
  currentView.value = 'server'; detailNode.value = node; detailTab.value = 'overview'; detailMetrics.value = null; detailProjects.value = []; detailContainers.value = []; detailEvents.value = []; detailLoading.value = true
  const route = `#/servers/${node.id}`
  if (updateRoute && window.location.hash !== route) window.history.pushState(null, '', route)
  try {
    const [metrics, projects, containers, events, resourceResult] = await Promise.allSettled([api.metrics(node.id), api.workloads(node.id), api.containers(node.id), api.events(node.id), api.resources('?include_hidden=true')])
    if (metrics.status === 'fulfilled') detailMetrics.value = metrics.value
    if (projects.status === 'fulfilled') detailProjects.value = projects.value.items
    if (containers.status === 'fulfilled') detailContainers.value = containers.value.items
    if (events.status === 'fulfilled') detailEvents.value = events.value.items
    if (resourceResult.status === 'fulfilled') resources.value = resourceResult.value.items
    for (const result of [metrics, projects, containers, events, resourceResult]) {
      if (result.status === 'rejected' && message(result.reason) !== 'resource not found') error.value = message(result.reason)
    }
  } finally { detailLoading.value = false }
}

async function refreshDetail() {
  if (!detailNode.value) return
  const currentTab = detailTab.value
  await showDetail(detailNode.value, false)
  detailTab.value = currentTab
}

async function refreshNodeReport() {
  const node = detailNode.value
  if (!node || reportRefreshing.value) return
  reportRefreshing.value = true
  reportRefreshMessage.value = ''
  reportRefreshError.value = false
  try {
    const result = await api.refreshNodeReport(node.id)
    await loadNodes()
    if (detailNode.value?.id === node.id && currentView.value === 'server') {
      await refreshDetail()
      reportRefreshMessage.value = t('上报完成 · {0}', formatTime(result.sampled_at))
    }
  } catch (e) {
    if (detailNode.value?.id === node.id && currentView.value === 'server') {
      reportRefreshError.value = true
      const code = (e as { code?: string })?.code
      const reason = code === 'agent_control_offline' ? t('Agent 已离线') : code === 'refresh_in_progress' ? t('正在采集，请稍后再试') : code === 'refresh_timeout' ? t('等待 Agent 上报超时') : code === 'refresh_unsupported' ? t('当前 Agent 不支持主动采集，请先升级') : message(e)
      reportRefreshMessage.value = t('采集失败：{0}', reason)
    }
  } finally { reportRefreshing.value = false }
}

function openBusinessCreate() {
  Object.assign(businessForm, { slug: '', name: '', description: '' })
  editingBusinessSlug.value = ''
  businessDialogOpen.value = true
}

function openBusinessEdit(business: BusinessRecord) {
  Object.assign(businessForm, { slug: business.slug, name: business.name, description: business.description || '' })
  editingBusinessSlug.value = business.slug
  businessDialogOpen.value = true
}

async function createBusiness() {
  businessSaving.value = true
  try {
    const input = { slug: businessForm.slug.trim().toLowerCase(), name: businessForm.name.trim(), description: businessForm.description.trim() || null }
    if (editingBusinessSlug.value) await api.updateBusiness(editingBusinessSlug.value, input)
    else await api.createBusiness(input)
    businessDialogOpen.value = false
    editingBusinessSlug.value = ''
    await loadBusinessCatalog()
  } catch (e) { error.value = message(e) }
  finally { businessSaving.value = false }
}

async function removeBusiness(business: BusinessRecord) {
  if (!window.confirm(t('删除业务“{0}”？只会删除业务及关联，不会删除其中的资源。', business.name))) return
  try { await api.deleteBusiness(business.slug); await loadBusinessCatalog(); navigate('business') }
  catch (e) { error.value = message(e) }
}

const assignmentResource = ref<ComponentRecord | null>(null)
const assignmentIDs = ref<string[]>([])
const assignmentError = ref('')
const assignmentSaving = ref(false)
const assignmentChanged = computed(() => {
  const existing = assignmentResource.value?.businesses || []
  return existing.length !== assignmentIDs.value.length || existing.some(b => !assignmentIDs.value.includes(b.id))
})
watch([currentView, () => identity.value?.workspace_id, canManageWorkspace], () => { assignmentResource.value = null })
function openBusinessAssignment(resource: ComponentRecord) {
  if (!canManageWorkspace.value || assignmentSaving.value) return
  assignmentIDs.value = resource.businesses.map(b => b.id)
  assignmentError.value = ''
  assignmentResource.value = resource
}
async function saveBusinessAssignment() {
  const resource = assignmentResource.value
  if (!resource || !assignmentChanged.value || assignmentSaving.value || !canManageWorkspace.value || workspaceSwitching.value) return
  assignmentSaving.value = true
  try {
    const updated = await api.replaceResourceBusinesses(resource.id, assignmentIDs.value)
    if (assignmentResource.value !== resource) return
    if (selectedComponent.value?.id === updated.id) selectedComponent.value = updated
    assignmentResource.value = null
    await loadBusinessCatalog()
  } catch (e) {
    if (assignmentResource.value === resource) assignmentError.value = message(e)
  } finally { assignmentSaving.value = false }
}

function openResourceEdit(resource: ComponentRecord) {
  Object.assign(resourceForm, { id: resource.id, name: resource.name, slug: resource.slug, businessIDs: resource.businesses.map((business) => business.id) })
  resourceDialogOpen.value = true
}

async function saveResource() {
  resourceSaving.value = true
  try {
    const updated = await api.updateResource(resourceForm.id, { name: resourceForm.name.trim(), slug: resourceForm.slug.trim().toLowerCase(), business_ids: resourceForm.businessIDs })
    resourceDialogOpen.value = false
    selectedComponent.value = updated
    await loadBusinessCatalog()
  } catch (e) { error.value = message(e) }
  finally { resourceSaving.value = false }
}

async function removeResource(resource: ComponentRecord) {
  if (!window.confirm(t('仅从 Noderivo 管理中移除“{0}”？\n\n不会删除实际服务器、容器、数据库、Agent 或生产数据。', resource.name))) return
  try { await api.archiveResource(resource.id); selectedComponent.value = null; await loadBusinessCatalog(); navigate('resources') }
  catch (e) { error.value = message(e) }
}

async function setResourceFlags(resource: ComponentRecord, flags: { favorite?: boolean; hidden?: boolean }) {
  try {
    const updated = await api.setResourceFlags(resource.id, flags)
    selectedComponent.value = selectedComponent.value?.id === updated.id ? updated : selectedComponent.value
    await loadBusinessCatalog()
  } catch (e) { error.value = message(e) }
}

function addResourceToBusiness(business: BusinessRecord) {
	resourcePickerBusiness.value = business
	resourcePickerQuery.value = ''
	resourcePickerIDs.value = []
	resourcePickerOpen.value = true
}

async function saveResourcePicker() {
	const business = resourcePickerBusiness.value
	if (!business || !resourcePickerIDs.value.length) return
	resourcePickerSaving.value = true
	try {
		for (const id of resourcePickerIDs.value) {
			const resource = resources.value.find((item) => item.id === id)
			if (resource && !resource.businesses.some((item) => item.id === business.id)) {
				await api.setResourceBusiness(resource.id, business.id, true)
			}
		}
		resourcePickerOpen.value = false
		await loadBusinessCatalog()
	} catch (e) { error.value = message(e) }
	finally { resourcePickerSaving.value = false }
}

async function unlinkResourceFromBusiness(resource: ComponentRecord, business: BusinessRecord) {
  if (!window.confirm(t('从 {0} 移除 {1}？资源本身会继续保留。', business.name, resource.name))) return
  try { await api.setResourceBusiness(resource.id, business.id, false); await loadBusinessCatalog() }
  catch (e) { error.value = message(e) }
}

function slugify(value: string) {
  return value.trim().toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 63)
}

function openClassification(candidate: ServiceCandidateRecord) {
  if (!candidateIsCurrent(candidate)) return
  classificationCandidate.value = candidate
  Object.assign(classificationForm, { mode: 'new', componentID: '', name: candidate.suggested_name, slug: slugify(candidate.suggested_name) || `resource-${candidate.id.slice(0, 8)}`, kind: candidate.type, businessIDs: [] })
}

function selectExistingComponent() {
  const componentID = classificationForm.componentID
  classificationForm.businessIDs = businesses.value.filter((business) => (componentsByBusiness.value[business.slug] || []).some((component) => component.id === componentID)).map((business) => business.id)
}

function updateClassificationName(event: Event) {
  const name = (event.target as HTMLInputElement).value
  classificationForm.slug = slugify(name) || (classificationCandidate.value ? `resource-${classificationCandidate.value.id.slice(0, 8)}` : 'resource')
}

async function classifyCandidate() {
  if (!classificationCandidate.value) return
  classificationSaving.value = true
  try {
    const component = await api.classifyCandidate(classificationCandidate.value.id, {
      mode: classificationForm.mode,
      component_id: classificationForm.componentID,
      name: classificationForm.name.trim(),
      slug: classificationForm.slug.trim(),
      kind: classificationForm.kind,
      business_ids: classificationForm.businessIDs,
    })
    const destinationID = classificationForm.businessIDs[0]
    classificationCandidate.value = null
    await loadBusinessCatalog()
    const business = businesses.value.find((item) => item.id === destinationID)
    const refreshed = business && (componentsByBusiness.value[business.slug] || []).find((item) => item.id === component.id)
    if (business && refreshed) showComponent(business, refreshed)
    else {
      const resource = resources.value.find((item) => item.id === component.id)
      if (resource) showResource(resource)
    }
  } catch (e) { error.value = (e as Error & { code?: string }).code === 'candidate_stale' ? t('该发现记录已过期，请等待 Agent 重新发现后再纳入管理。') : message(e) }
  finally { classificationSaving.value = false }
}

const batchRows = computed(() => {
  if (currentView.value === 'resources') {
    const group = resourceDevices.value.find(device => device.key === batchDevice.value)
    return group?.items.map(port => 'port:' + port.id) ?? []
  }
  const group = discoveryDevices.value.find(device => device.id === batchDevice.value)
  return group?.candidates.map(item => 'candidate:' + item.id) ?? []
})
const selectableRows = computed(() => batchRows.value.filter(key => !pendingReview.has(key)))
const matchedSelection = computed(() => {
  const selected = new Set(selectedRows.value)
  return selectableRows.value.filter(key => selected.has(key))
})
const batchActionLabels = computed(() => ({ favorite: t('加入空间常用'), unfavorite: t('移出空间常用'), link: t('加入业务'), unlink: t('移出业务'), hide: t('隐藏'), restore: t('恢复显示') } as const))
type ResourceBatchAction = keyof typeof batchActionLabels.value
const resourceBatchAction = ref<ResourceBatchAction | ''>('')
const batchBusinessID = ref('')
const targetsBusiness = computed(() => resourceBatchAction.value === 'link' || resourceBatchAction.value === 'unlink')
watch([resourceBatchAction, batchBusinessID], () => { confirmingBatch.value = false }, { flush: 'sync' })
function applyResourceBatch(label: string) {
  const action = resourceBatchAction.value
  if (!action || (targetsBusiness.value && !batchBusinessID.value)) return
  const business = targetsBusiness.value ? businesses.value.find(item => item.id === batchBusinessID.value) : undefined
  if (targetsBusiness.value && !business) return
  void changeReviewRows(matchedSelection.value, action === 'restore', label, true, { action, business })
}
const restoringBatch = computed(() => currentView.value === 'resources' ? directory.value === 'hidden' : discoveryView.value === 'ignored')
function toggleBatch(key = '') {
  batchEdit++
  resourceBatchAction.value = ''
  batchBusinessID.value = ''
  confirmingBatch.value = false
  batchDevice.value = key === batchDevice.value ? '' : key
  selectedRows.value = []
}
function resetReviewSession() {
  reviewSession++
  pendingReview.clear()
  reviewNotices.value = []
  toggleBatch()
}
watch([() => identity.value?.workspace_id, canManageWorkspace], resetReviewSession, { flush: 'sync' })
watch([currentView, directory, discoveryView, discoveryQuery, resourceQuery, unnamedOnly, resourceFavoriteOnly, resourceMethod,
  resourceAccessFilter, resourceTypeFilter, resourceBusinessFilter, resourceStatusFilter], () => toggleBatch(), { flush: 'sync' })
watch(() => JSON.stringify(matchedSelection.value), () => { confirmingBatch.value = false })

type ResourceBulkEdit = { action: ResourceBatchAction; business?: BusinessRecord }
async function writeReviewRow(key: string, restore: boolean, edit?: ResourceBulkEdit): Promise<() => void> {
  const id = key.slice(key.indexOf(':') + 1)
  if (key.startsWith('port:')) {
    let updated: ComponentRecord
    if (edit?.business) {
      updated = await api.setResourceBusiness(id, edit.business.id, edit.action === 'link')
    } else if (edit?.action === 'favorite' || edit?.action === 'unfavorite') {
      updated = await api.setResourceFlags(id, { favorite: edit.action === 'favorite' })
    } else {
      updated = await api.setResourceFlags(id, { hidden: !restore })
    }
    return () => {
      const index = resources.value.findIndex(item => item.id === id)
      if (index >= 0) resources.value[index] = updated
      if (selectedComponent.value?.id === id) selectedComponent.value = updated

    }
  }
  const item = restore ? await api.restoreCandidate(id) : await api.ignoreCandidate(id)
  return () => {
    candidates.value = candidates.value.filter(candidate => candidate.id !== id)
    ignoredCandidates.value = ignoredCandidates.value.filter(candidate => candidate.id !== id)
    const destination = restore ? candidates : ignoredCandidates
    destination.value.push(item)
  }
}
async function changeReviewRows(keys: string[], restore: boolean, label: string, batch = false, bulkEdit?: ResourceBulkEdit) {
  const rows = keys.filter(key => !pendingReview.has(key))
  if (!rows.length || !canManageWorkspace.value || workspaceSwitching.value) return
  const keepSelection = bulkEdit && !['hide', 'restore'].includes(bulkEdit.action)
  const needsConfirmation = !bulkEdit || ['hide', 'restore', 'unlink'].includes(bulkEdit.action)
  if (batch && needsConfirmation && !confirmingBatch.value) { confirmingBatch.value = true; return }
  confirmingBatch.value = false
  const session = reviewSession
  const edit = batchEdit
  const failed: string[] = []
  let reason = ''
  reviewNotices.value = reviewNotices.value.filter(item => !item.undo || !rows.includes(item.undo))
  for (const key of rows) pendingReview.add(key)
  if (batch) selectedRows.value = selectedRows.value.filter(key => !rows.includes(key))
  for (const key of rows) {
    if (session !== reviewSession) return
    try {
      const patch = await writeReviewRow(key, restore, bulkEdit)
      if (session !== reviewSession) return
      patch()
      catalogPatches?.push(patch)
    } catch (e) { failed.push(key); reason = message(e) }
    finally { if (session === reviewSession) pendingReview.delete(key) }
  }
  if (session !== reviewSession) return
  if (batch && batchEdit === edit) {
    selectedRows.value = [...new Set([...selectedRows.value, ...(keepSelection && !failed.length ? rows.filter(key => batchRows.value.includes(key)) : failed)])]
    if (!selectedRows.value.length && !batchRows.value.some(key => pendingReview.has(key))) toggleBatch()
  }
  const action = bulkEdit ? batchActionLabels.value[bulkEdit.action] + (bulkEdit.business ? '「' + bulkEdit.business.name + '」' : '') : restore ? t('恢复') : currentView.value === 'resources' && directory.value === 'visible' ? t('隐藏') : t('忽略')
  const done = batch ? t('{0}：已{1} {2} 项', label, action, rows.length - failed.length) : failed.length ? label : t('已{0}“{1}”', action, label)
  reviewNotices.value.unshift({ id: ++reviewNoticeID, text: failed.length ? t('{0}，{1} 项失败：{2}', done, failed.length, reason) : done,
    undo: !batch && !restore && !failed.length ? rows[0] : undefined })
}
function dismissReviewNotice(id: number) {
  reviewNotices.value = reviewNotices.value.filter(item => item.id !== id)
}

function openContainerDetail(container: ContainerRecord) {
  selectedContainer.value = { ...container, ports: container.ports || [] }
}

const connectCommand = computed(() => {
  if (!connectPlan.value) return ''
  return `noderivo connect ${connectPlan.value.component.id}:${connectPlan.value.capability.type} --node ${connectPlan.value.placement.node_id} --placement ${connectPlan.value.placement.id}`
})
async function copyConnectCommand(command: string) {
  connectCopied.value = false
  connectCopyError.value = ''
  try { await navigator.clipboard.writeText(command); connectCopied.value = true }
  catch { connectCopyError.value = t('复制失败，请手动选择命令。') }
}
async function copyInventory(key: string, value: string | null | undefined) {
  if (!value) return
  try { await navigator.clipboard.writeText(value); inventoryCopied.value = key; window.setTimeout(() => { if (inventoryCopied.value === key) inventoryCopied.value = '' }, 1500) }
  catch { error.value = t('复制失败，请手动选择内容。') }
}

function machineIDSummary(value: string | null) {
  if (!value) return t('尚未上报')
  return value.length > 16 ? `${value.slice(0, 8)}…${value.slice(-4)}` : value
}
function systemLabel(node: NodeRecord) { return [node.os, node.os_version, node.architecture].filter(Boolean).join(' · ') || t('等待系统信息') }
function addressWithPrefix(address: { address: string; prefix: number } | null) { return address ? `${address.address}/${address.prefix}` : t('尚未上报') }
function freshness(value: string | null | undefined, prefix = t('最后上报')) {
  if (!value) return t('{0}时间未知', prefix)
  const seconds = Math.max(0, Math.floor((Date.now() - new Date(value).getTime()) / 1000))
  if (seconds < 60) return t('{0}刚刚', prefix)
  if (seconds < 3600) return t('{0}{1} 分钟前', prefix, Math.floor(seconds / 60))
  if (seconds < 86400) return t('{0}{1} 小时前', prefix, Math.floor(seconds / 3600))
  return t('{0}{1} 天前', prefix, Math.floor(seconds / 86400))
}

function onUnauthorized() { authenticated.value = false; identity.value = null; nodes.value = []; businesses.value = []; businessSystems.value = [] }
function emptyToNull(value: string | null) { return value?.trim() || null }
function message(value: unknown) { return value instanceof Error ? value.message : t('发生未知错误') }
function revealToken(nodeName: string, token: string) { tokenNodeName.value = nodeName; revealedToken.value = token; tokenCopied.value = false }
async function copyToken() {
  try { await navigator.clipboard.writeText(revealedToken.value); tokenCopied.value = true }
  catch { error.value = t('复制失败，请手动选择并保存 Token。') }
}
async function copyInstallCommand() {
  try { await navigator.clipboard.writeText(installCommand.value); commandCopied.value = true }
  catch { error.value = t('复制失败，请手动选择安装命令。') }
}
function closeToken() { revealedToken.value = ''; tokenNodeName.value = ''; tokenCopied.value = false }
function formatPercent(value: number | null) { return value === null ? '—' : `${value.toFixed(1)}%` }
function formatBytes(value: number) { if (!value) return '0 B'; const units=['B','KB','MB','GB','TB']; const i=Math.min(Math.floor(Math.log(value)/Math.log(1024)),units.length-1); return `${(value/1024**i).toFixed(i>2?1:0)} ${units[i]}` }
function dockerState(node: NodeRecord) {
  if (!node.docker_error_code) return node.docker_last_success_at ? t('采集正常') : t('等待首次采集')
  if (node.docker_error_code === 'DOCKER_NOT_FOUND' && !node.docker_last_success_at) return t('未发现 Docker')
  if (node.docker_error_code === 'DOCKER_PERMISSION_DENIED') return t('Agent 无权读取 Docker socket')
  if (node.docker_error_code === 'DOCKER_API_INCOMPATIBLE') return t('Docker API 与当前 Agent 不兼容')
  return t('采集失败：{0}', node.docker_error_code)
}
const dockerAccessRepairCommand = 'sudo usermod -aG docker noderivo-agent && sudo systemctl restart noderivo-agent'
function formatPort(port: Port) { return port.host_port ? `${port.host_ip || '0.0.0.0'}:${port.host_port} → ${port.container_port}/${port.protocol}` : `${port.container_port}/${port.protocol}` }
function problemLabel(type: string) { return type.replaceAll('_', ' ') }
async function openProblem(problem: Problem) { const node = nodes.value.find((item) => item.id === problem.node_id); if (!node) return; await showDetail(node); if (problem.type.startsWith('CONTAINER_') || problem.type === 'SWARM_REPLICAS') detailTab.value = 'containers' }
async function setProblemAcknowledged(problem: Problem) {
  try { await api.acknowledgeProblem(problem.id, !problem.acknowledged_at); await loadNodes() }
  catch (e) { error.value = message(e); errorView.value = 'issues' }
}
function statusLabel(node: NodeRecord) {
  if (node.status === 'ONLINE') return t('在线')
  if (node.status === 'OFFLINE') return t('离线')
  return t('等待安装')
}

function resourceDisplayName(resource: ComponentRecord) {
  if (resource.needs_review) return resource.compose_service || resource.container_name || reviewEndpoint(resource)
  if (!resource.display_label && /^Host TCP :[0-9]+$/.test(resource.name) && httpProfiles.value[resource.id]) return t('{0} · Web 服务 :{1}', resource.placements[0]?.node_name || t('宿主机'), resource.tcp_port)
  return resource.display_name || resource.name || resource.slug
}
function endpointOrigin(resource: ComponentRecord) {
  const runtime = resource.compose_service || resource.container_name
  const source = runtime ? t('容器 · {0}', runtime) : resource.placements.some(p => p.runtime_ref?.startsWith('socket:')) ? t('宿主机监听') : t('运行位置')
  return [resource.placements.map(p => p.node_name).filter(Boolean).join('、'), source, resource.listen_address, resource.tcp_port ? `${resource.tcp_port}/TCP` : ''].filter(Boolean).join(' · ')
}
function resourceSearchTerms(resource: ComponentRecord) {
  return [hostListenerScope(resource) ? t('宿主机监听 · ') + hostListenerScope(resource) : '', reviewEndpoint(resource), resourceDisplayName(resource), resource.kind, resourceConnectionLabel(resource), resource.name, resource.slug, resource.listen_address || '', resource.location_summary, resource.container_name || '', resource.compose_service || '', resource.display_label || '', resource.tcp_port?.toString() || '', resourceTypeLabel(resource), resource.web_protocol || '', ...resource.businesses.flatMap((business) => [business.name, business.slug]), ...resource.placements.flatMap((placement) => [placement.node_name, placement.id])]
}
function resourceContextLabel(resource: ComponentRecord) {
  const businesses = resource.businesses.map((business) => business.name).join('、') || t('未归属')
  const locations = resource.placements.length > 1
    ? resource.placements.map((placement) => `${placement.node_name || t('未知主机')}/${placement.id.slice(0, 8)}`).join('、')
    : resource.placements[0]?.node_name || t('位置未确认')
  return `${businesses} · ${locations}${resource.placements.length > 1 ? t(' · {0} 个运行位置', resource.placements.length) : ''}`
}
function resourceTypeKey(resource: ComponentRecord) { return resource.kind === 'postgres' ? 'PostgreSQL' : resource.kind === 'tcp' ? (httpProfiles.value[resource.id] || resource.web_protocol === 'http/1.1' ? 'Web 服务' : 'TCP 服务') : '主机登录' }
function resourceTypeLabel(resource: ComponentRecord) { return displayMessage(resourceTypeKey(resource)) }
function endpointEvidenceLabel(resource: ComponentRecord) { return resource.endpoint_declared && resource.endpoint_listening ? t('Docker 声明 + 实际监听') : resource.endpoint_listening ? t('实际监听') : resource.endpoint_declared ? t('Docker 声明') : t('服务推断') }
function resourceSubtitle(resource: ComponentRecord) { return [resourceTypeLabel(resource), resource.location_summary].filter(Boolean).join(' · ') }
function resourceStatus(resource: ComponentRecord) { return resource.display_status || resource.status }
function resourceStatusLabel(resource: ComponentRecord) {
	return resourceStatusValueLabel(resourceStatus(resource))
}
function resourceStatusValueLabel(value: string) { return ({ ONLINE: t('在线'), OFFLINE: t('离线'), RUNNING: t('运行中'), STOPPED: t('已停止'), DEGRADED: t('异常'), UNREACHABLE: t('不可达'), UNKNOWN: t('未知') } as Record<string, string>)[value] || value }
function resourceStatusClass(resource: ComponentRecord) { return ['ONLINE', 'RUNNING'].includes(resourceStatus(resource)) ? 'online' : 'offline' }
function resourceConnectionLabel(resource: ComponentRecord) {
  if (resource.kind === 'ssh') return 'SSH'
  return resource.tcp_port ? `${resource.tcp_port}/TCP` : resourceTypeLabel(resource)
}
function resourceUnavailableLabel(resource: ComponentRecord) {
  if (resource.discovery_state === 'MISSING') return t('已失联')
  if (resourceStatus(resource) === 'STOPPED') return t('已停止')
  if (resource.placements.length && resource.placements.every((placement) => {
    const node = nodes.value.find((item) => item.id === placement.node_id)
    return node && (node.status === 'OFFLINE' || !node.agent_control_online)
  })) return t('Agent 离线')
  if (['OFFLINE', 'UNREACHABLE'].includes(resourceStatus(resource))) return t('运行位置不可达')
  return t('暂无可用连接')
}
function placementDialLabel(strategy: string | undefined) {
  return ({ host_tcp: 'Host TCP', docker_ip: t('Docker 内部 IP（连接时验证）'), docker_ip_socket_fallback: t('Docker 内部 IP；失败时尝试已配置的 Unix Socket') } as Record<string, string>)[strategy || ''] || t('未确认')
}
function resourcePrimaryAction(resource: ComponentRecord) {
  if (resource.kind === 'tcp' && resource.available_actions.includes('tcp')) {
    if (httpProfiles.value[resource.id]) return 'web'
    if (resource.web_protocol === 'http/1.1' && canManageWorkspace.value) return 'web_enable'
  }
  return resource.available_actions[0] || null
}
function resourceActionLabel(action: string | null) { return action === 'ssh' ? t('连接 SSH') : action === 'tcp' ? t('连接 TCP') : action === 'web' ? t('打开网页') : action === 'web_enable' ? t('启用并打开') : 'PostgreSQL' }
async function openResourceAction(resource: ComponentRecord, business: BusinessRecord | null = null, nodeID = '') {
	resourceActionError.value = ''
	resourceActionView.value = currentView.value
	const action = resourcePrimaryAction(resource)
	if (!action) return
  if (action === 'web') { await openHTTPResource(resource); return }
	if (action === 'web_enable') { await enableAndOpenHTTPResource(resource); return }
	const capability = resource.capabilities.find((item) => item.type === action)
	if (capability) await openCapability(business, resource, capability, nodeID)
}
function serverResourceActionLabel(resource: ComponentRecord) {
  const action = resourcePrimaryAction(resource)
  return (action === 'web' || action === 'web_enable') && resource.placements.length > 1 ? t('查看资源') : resourceActionLabel(action)
}
async function openServerResourceAction(resource: ComponentRecord) {
  if (!detailNode.value) return
  const action = resourcePrimaryAction(resource)
  if ((action === 'web' || action === 'web_enable') && resource.placements.length > 1) { showResource(resource, null, detailNode.value.id); return }
  await openResourceAction(resource, null, detailNode.value.id)
}
async function openResourceCLI(resource: ComponentRecord, business: BusinessRecord | null = null) {
  const capability = resource.capabilities.find((item) => item.type === 'tcp')
  if (capability) await openCapability(business, resource, capability)
}
async function confirmHTTPResource(resource: ComponentRecord) {
  if (!window.confirm(t('确认 {0} 是 HTTP/1.1 服务并启用浏览器访问？仅授权当前 Resource，非 HTTP 请继续使用本地连接。', resourceDisplayName(resource)))) return
  const sourceView = currentView.value
  try { await api.confirmResourceHTTP(resource.id); httpProfiles.value[resource.id] = true }
  catch (e) { if (currentView.value === sourceView) { resourceActionView.value = sourceView; resourceActionError.value = message(e) } }
}
async function enableAndOpenHTTPResource(resource: ComponentRecord) {
  if (!window.confirm(t('已识别 {0} 响应 HTTP/1.1。确认将此 Resource 启用浏览器访问？Workspace 成员将可打开。', resourceDisplayName(resource)))) return
  const sourceView = currentView.value
  const tabName = `nd-access-${Date.now()}-${Math.random().toString(36).slice(2)}`
  const tab = window.open('about:blank', tabName)
  if (!tab) { resourceActionError.value = t('浏览器阻止了新窗口，请允许弹窗后重试。'); resourceActionView.value = currentView.value; return }
  try {
    await api.confirmResourceHTTP(resource.id)
    httpProfiles.value[resource.id] = true
    await openHTTPResource(resource, tab, tabName)
  } catch (e) { tab.close(); if (currentView.value === sourceView) { resourceActionError.value = message(e); resourceActionView.value = sourceView } }
}
async function disableHTTPResource(resource: ComponentRecord) {
  const sourceView = currentView.value
  try { await api.disableResourceHTTP(resource.id); httpProfiles.value[resource.id] = false }
  catch (e) { if (currentView.value === sourceView) { resourceActionView.value = sourceView; resourceActionError.value = message(e) } }
}
async function openHTTPResource(resource: ComponentRecord, existingTab?: Window | null, existingTabName?: string) {
  const sourceView = currentView.value
  resourceActionView.value = sourceView
  const tabName = existingTabName || `nd-access-${Date.now()}-${Math.random().toString(36).slice(2)}`
  const tab = existingTab || window.open('about:blank', tabName)
  if (!tab) { resourceActionError.value = t('浏览器阻止了新窗口，请允许弹窗后重试。'); return }
  try {
    tab.document.write(t('<!doctype html><title>Noderivo</title><p>正在打开资源…</p>')); tab.document.close()
    const session = await createAuthorizedWebSession(resource.id)
    const form = document.createElement('form')
    form.method = 'POST'; form.action = new URL(session.handoff_path, session.access_url).href; form.target = tabName
    for (const [name, value] of Object.entries({ session_id: session.session_id, handoff_code: session.handoff_code })) {
      const input = document.createElement('input'); input.type = 'hidden'; input.name = name; input.value = value; form.appendChild(input)
    }
    document.body.appendChild(form); form.submit(); form.remove()
  } catch (e) { tab.close(); if (currentView.value === sourceView) resourceActionError.value = message(e) }
}
function candidateStatusLabel(value: string) { return ({ RUNNING: t('运行中'), STOPPED: t('已停止'), DEGRADED: t('异常'), UNKNOWN: t('未知') } as Record<string, string>)[value] || value }
function candidateIsCurrent(candidate: ServiceCandidateRecord, now = Date.now()) { return now - Date.parse(candidate.last_seen_at) < 15 * 60_000 }
function openResourceDirectory(target: ResourceDirectory) {
  clearResourceFilters()
  directory.value = target
  resourceAdvancedOpen.value = false
  navigate('resources')
}

function ingressObservation(entryKey: string) {
  const route = ingressEvidence.value.get(entryKey)
  if (!route?.last_seen_at) return t('发现时间未知')
  return (route.discovery_status === 'current' ? t('当前发现') : t('历史发现')) + t(' · 最近发现 ') + formatTime(route.last_seen_at)
}
async function showIngressRoutes(nodeID: string) {
  const node = nodes.value.find(item => item.id === nodeID)
  if (!node) return
  await showDetail(node)
  await nextTick()
  if (detailNode.value?.id === nodeID) ingressSection.value?.focus()
}
function openIngressNode(nodeID: string) {
  const node = nodes.value.find((item) => item.id === nodeID)
  if (node) void showDetail(node)
}
async function editIngressGroup(system: BusinessSystem) {
  const name = window.prompt(t('入口分组名称'), system.name)
  if (name === null) return
  const businessId = window.prompt(t('入口分组编号（仅整理发现的入口，不创建 Business）'), system.id.replace(/^manual:/, ''))
  if (!businessId) return
  try {
    await Promise.all(system.entry_points.map((entry) => api.saveBusinessRule(entry.entry_key, businessId, name.trim())))
    await loadNodes()
  } catch (e) { error.value = message(e) }
}

function agentStatusLabel(node: NodeRecord) {
  if (!node.agent_version) return t('尚未安装')
  if (!node.agent_control_online) return t('连接中断')
  if (node.agent_upgrade_available) return t('可升级')
  return t('运行正常')
}

function environmentLabel(value: NodeRecord['environment']) { return value ? ({ production: t('生产'), staging: t('预发布'), development: t('开发'), infrastructure: t('基础设施') } as const)[value] : t('未设置环境') }
function criticalityLabel(value: NodeRecord['criticality']) { return ({ NORMAL: t('普通'), IMPORTANT: t('重要'), CRITICAL: t('核心') } as const)[value] }
function visibleRoles(node: NodeRecord) { return node.roles.filter((role) => role.state !== 'hidden') }
function roleLabel(role: NodeRole) {
  return role.source === 'manual' ? role.label : displayMessage(role.label)
}
function suggestedPurpose(node: NodeRecord) {
  if (locale.value !== 'en' || !node.suggested_purpose) return node.suggested_purpose
  const roles = visibleRoles(node).map(roleLabel)
  const prefix = node.environment ? environmentLabel(node.environment) + ': ' : ''
  return roles.length ? prefix + new Intl.ListFormat('en').format(roles) : node.suggested_purpose
}
function hostingSummary(node: NodeRecord) { const names = node.hosting.slice(0, 3).map((item) => item.name); return names.length ? `${names.join(' · ')}${node.hosting.length > 3 ? ` · +${node.hosting.length - 3}` : ''}` : t('等待自动发现') }
function nodeResourceCount(nodeID: string) { return visibleResources.value.filter((resource) => resource.placements.some((placement) => placement.node_id === nodeID)).length }
function hostingCategoryLabel(value: string) { return ({ core: t('核心能力'), network: t('网络能力'), application: t('业务项目'), data: t('数据服务') } as Record<string, string>)[value] || value }
function groupedHosting(node: NodeRecord) { return ['core', 'network', 'application', 'data'].map((category) => ({ category, items: node.hosting.filter((item) => item.category === category) })).filter((group) => group.items.length) }
function impactRiskLabel(value: NodeRecord['impact']['risk']) { return ({ LOW: t('较低'), WARNING: t('需要确认'), CRITICAL: t('严重') } as const)[value] }
function eventLabel(value: string) { return ({ DISCOVERED: t('首次发现'), REMOVED: t('已消失'), STOPPED: t('已停止'), UPGRADE_REQUESTED: t('请求升级'), SUCCEEDED: t('升级完成'), FAILED: t('升级失败') } as Record<string, string>)[value] || value }
function formatTime(value: string) { return new Intl.DateTimeFormat(locale.value, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }).format(new Date(value)) }

onMounted(() => { window.addEventListener('noderivo:unauthorized', onUnauthorized); window.addEventListener('popstate', applyRoute); void checkSession(); refreshTimer = window.setInterval(() => { if (authenticated.value) void loadNodes() }, 5_000) })
onUnmounted(() => { window.removeEventListener('noderivo:unauthorized', onUnauthorized); window.removeEventListener('popstate', applyRoute); if (refreshTimer) window.clearInterval(refreshTimer) })
</script>

<template>
  <main v-if="checking" class="center"><p>{{ t('正在连接 Noderivo…') }}</p></main>

  <main v-else-if="accountAction || !authenticated" class="center">
    <div class="auth-panel">
      <PublicAccountForm v-if="accountAction" :key="accountAction + accountToken" :purpose="accountAction" :token="accountToken" @close="closeAccountForm" />
      <form v-else class="login card" @submit.prevent="login">
        <div class="brand">ND</div>
        <h1>Noderivo</h1>
        <p class="muted">{{ t('发现、整理并安全访问基础设施资源') }}</p>
        <p v-if="accountNotice" role="status">{{ displayMessage(accountNotice) }}</p>
        <label>{{ t('用户名') }}<input v-model="username" autocomplete="username" required /></label>
        <label>{{ t('密码') }}<input v-model="password" type="password" autocomplete="current-password" required /></label>
        <p v-if="error" class="error">{{ displayMessage(error) }}</p>
        <button :disabled="busy">{{ busy ? t('登录中…') : t('登录') }}</button>
        <div class="login-links">
          <a v-if="accountOptions.signup" href="#/account/signup">{{ t('创建账号') }}</a>
          <a v-if="accountOptions.recovery" href="#/account/reset">{{ t('忘记密码') }}</a>
          <a :href="locale === 'en' ? 'https://docs.noderivo.com/en/' : 'https://docs.noderivo.com/zh/'" target="_blank" rel="noopener noreferrer">{{ t('官方文档') }}</a>
        </div>
      </form>
      <LanguageSwitch />
    </div>
  </main>

  <div v-else class="app-shell" :class="{ 'nav-hidden': navHidden }" :style="{ '--nav-width': navWidth + 'px' }">
    <header class="console-header">
      <button class="nav-toggle secondary" aria-controls="console-navigation" :aria-expanded="!navHidden" :aria-label="navHidden ? t('展开导航') : t('收起导航')" :title="navHidden ? t('展开导航') : t('收起导航')" @click="toggleNav">☰</button>
      <h1 class="console-title" :title="pageTitle">{{ pageTitle }}</h1>
      <div v-if="showSpaceContext && currentView !== 'platform'" class="compact-space"><WorkspaceSwitcher v-model="selectedWorkspaceID" :items="workspaces" :active="activeWorkspace" :busy="workspaceSwitching" :admin="identity?.role === 'admin'" @change="selectWorkspace"/></div>
      <details ref="accountMenu" class="account-menu" @keydown.esc="closeAccountMenu(); accountMenu?.querySelector('summary')?.focus()">
        <summary><span>{{ identity?.username }}</span></summary>
        <div><small>{{ identity?.role === 'admin' ? t('平台管理员') : t('普通用户') }}</small><button @click="closeAccountMenu(); navigate('settings')">{{ t('账户与安全') }}</button>
          <LanguageSwitch in-menu />
          <a :href="locale === 'en' ? 'https://docs.noderivo.com/en/' : 'https://docs.noderivo.com/zh/'" target="_blank" rel="noopener noreferrer">{{ t('官方文档') }}</a><button @click="closeAccountMenu(); logout()">{{ t('退出登录') }}</button></div>
      </details>
    </header>
    <aside id="console-navigation" class="sidebar">
      <div class="console-brand"><span class="brand small">ND</span><strong>Noderivo</strong></div>
      <div v-if="showSpaceContext" class="sidebar-context"><WorkspaceSwitcher v-model="selectedWorkspaceID" :items="workspaces" :active="activeWorkspace" :busy="workspaceSwitching" :admin="identity?.role === 'admin'" @change="selectWorkspace"/></div>
      <nav :aria-label="t('主导航')">
        <button :class="{ active: currentView === 'overview' }" @click="navigate('overview')"><span>⌂</span>{{ t('概览') }}</button>
        <button :class="{ active: ['resources', 'component-detail', 'services'].includes(currentView) }" @click="navigate('resources')"><span>▤</span>{{ t('资源') }}</button>
        <button :class="{ active: ['business','business-detail'].includes(currentView) }" @click="navigate('business')"><span>◇</span>{{ t('业务') }}</button>
        <button :class="{ active: currentView === 'servers' || currentView === 'ingress' || currentView === 'server' }" @click="navigate('servers')"><span>▣</span>{{ t('基础设施') }}</button>

        <button class="nav-secondary" :class="{ active: currentView === 'workspaces' }" @click="navigate('workspaces')"><span>▦</span>{{ t('空间设置') }}</button>
        <button v-if="identity?.role === 'admin'" class="platform-entry" :class="{ active: currentView === 'platform' }" @click="navigate('platform')"><span>▥</span>{{ t('平台管理') }}</button>
      </nav>
      <div class="nav-resize" role="separator" tabindex="0" aria-orientation="vertical" :aria-label="t('调整导航宽度')" aria-controls="console-navigation"
        :aria-valuemin="minNavWidth" :aria-valuemax="maxNavWidth" :aria-valuenow="navWidth"
        @pointerdown.prevent="($event.currentTarget as HTMLElement).setPointerCapture($event.pointerId)" @pointermove="dragNav" @lostpointercapture="saveLayout" @keydown="stepNav"></div>
    </aside>

    <main class="workspace" :class="{ 'settings-width': ['platform', 'workspaces', 'settings'].includes(currentView) }">
      <p v-if="currentView !== 'settings' && identity?.role === 'admin' && recoveryStatus && !recoveryStatus.verified_email && (accountOptions.recovery || recoveryStatus.required)" class="banner workspace-banner">{{ t('尚未设置管理员恢复邮箱。') }}<button class="link" @click="navigate('settings')">{{ t('前往账户与安全') }}</button></p>
      <p v-if="error && errorView === currentView" class="error banner workspace-banner" role="alert"><span>{{ displayMessage(error) }}</span><button class="link" @click="error = ''">{{ t('关闭') }}</button></p>
      <p v-if="resourceActionError && resourceActionView === currentView" class="error banner workspace-banner" role="alert"><span>{{ t('资源访问失败：') }}{{ displayMessage(resourceActionError) }}</span><button class="link" @click="resourceActionError = ''">{{ t('关闭') }}</button></p>

      <section v-if="!identity?.workspace_id && currentView !== 'platform' && currentView !== 'settings'" class="card empty">
        <p>{{ t('请让工作空间负责人将你的账号添加为成员。') }}</p>
        <button v-if="identity?.role === 'admin'" @click="selectWorkspaceForCreation">{{ t('新建工作空间') }}</button>
        <button class="secondary" @click="checkSession">{{ t('刷新空间列表') }}</button>
      </section>
      <template v-else-if="currentView === 'overview'">
        <section class="page-heading"><div><p>{{ t('从“资源”查找并访问当前 Workspace 中的资源；业务归组和服务器信息可按需查看。') }}</p></div><div class="page-actions"><button v-if="canManageWorkspace && emptyWorkspace" @click="openAddServer">{{ t('接入第一台服务器') }}</button><button v-else @click="navigate('resources')">{{ t('查看资源') }}</button><button class="secondary" @click="loadBusinessCatalog">{{ t('刷新') }}</button></div></section>
        <section class="status-summary card">
          <div><strong>{{ overview?.online_nodes || 0 }} / {{ overview?.nodes || 0 }}</strong><span>{{ t('在线服务器') }}</span></div>
          <div><strong>{{ visibleResources.length }}</strong><span>{{ t('可见资源') }}</span></div>
          <div v-if="canManageWorkspace" :class="{ warning: currentCandidateCount > 0 }"><strong>{{ currentCandidateCount }}</strong><span>{{ t('待纳管候选') }}</span></div>
          <div :class="{ warning: pendingProblems.length }"><strong>{{ pendingProblems.length }}</strong><span>{{ t('待处理问题') }}</span></div>
        </section>
        <section class="settings-grid">
          <article class="card settings-card"><div class="section-heading"><div><p class="eyebrow">{{ t('收藏') }}</p><h2>{{ t('空间常用资源') }}</h2></div><button class="link" @click="navigate('resources')">{{ t('查看资源') }}</button></div><div v-for="resource in favoriteResources.slice(0,5)" :key="resource.id" class="business-service"><button class="row-link resource-summary" @click="showResource(resource)"><span><strong>{{ resourceDisplayName(resource) }}</strong><small>{{ resourceSubtitle(resource) }}</small></span></button><button v-if="resourcePrimaryAction(resource)" @click="openResourceAction(resource)">{{ resourceActionLabel(resourcePrimaryAction(resource)) }}</button></div><p v-if="!favoriteResources.length" class="muted">{{ canManageWorkspace ? t('可在资源详情中收藏空间常用资源。') : t('空间暂未设置常用资源，可前往资源页查找。') }}</p></article>
          <article class="card settings-card">
            <div class="section-heading"><h2>{{ t('待处理') }}</h2></div>
            <button v-if="canManageWorkspace && currentCandidateCount" class="business-service row-link" @click="openCandidates('current')">
              <strong>{{ currentCandidateCount }} {{ t('个待确认服务') }}</strong><span>{{ t('查看候选 →') }}</span>
            </button>
            <button v-if="pendingProblems.length" class="business-service row-link" @click="navigate('issues')">
              <strong>{{ pendingProblems.length }} {{ t('项运行问题') }}</strong><span>{{ t('查看问题 →') }}</span>
            </button>
            <p v-if="!pendingProblems.length && (!canManageWorkspace || !currentCandidateCount)" class="muted">{{ t('当前没有待处理事项。') }}</p>
          </article>
        </section>
      </template>

      <template v-else-if="currentView === 'business'">
        <div class="business-toolbar">
          <input v-model="businessCatalogQuery" type="search" :aria-label="t('搜索业务清单')" :placeholder="t('搜索业务、资源、设备或端口')" />
          <button class="secondary" :disabled="servicesLoading" @click="loadBusinessCatalog">{{ t('刷新') }}</button>
          <button v-if="canManageWorkspace" @click="openBusinessCreate">{{ t('添加业务') }}</button>
        </div>
        <p v-if="resourceLoadError" class="error" role="alert">{{ displayMessage(resourceLoadError) }}</p>
        <p v-if="servicesLoading && !businessCatalog.length" class="card inline-empty" role="status">{{ t('正在加载业务资源…') }}</p>
        <section v-else-if="businessCatalog.length" class="business-card-grid">
          <article v-for="entry in businessCatalog" :key="entry.business.id" class="card business-inventory" :class="{ 'business-attention': entry.issueCount }">
            <div class="business-inventory-heading">
              <div><h2><button class="row-link" @click="showBusiness(entry.business)">{{ entry.business.name }}</button></h2>
                <p v-if="entry.business.description">{{ entry.business.description }}</p>
                <small v-if="entry.count">{{ entry.count }} {{ t('个可见资源 ·') }} {{ entry.deviceCount }} {{ t('台设备') }}<span v-if="entry.issueCount" class="stale"> · {{ entry.issueCount }} {{ t('项需关注') }}</span></small>
              </div>
              <button v-if="canManageWorkspace" class="secondary" @click="addResourceToBusiness(entry.business)">{{ t('添加资源') }}</button>
            </div>
            <div v-for="resource in entry.rows" :key="resource.id" class="business-inventory-resource">
              <button class="row-link" @click="showComponent(entry.business, resource)">
                <strong>{{ resource.needs_review ? reviewEndpoint(resource) : resourceDisplayName(resource) }}</strong>
                <small>{{ resourceTypeLabel(resource) }}<template v-if="resource.needs_review && (resource.compose_service || resource.container_name)"> · {{ resource.compose_service || resource.container_name }}</template><template v-if="resource.tcp_port && !resource.needs_review"> · {{ reviewEndpoint(resource) }}</template></small>
              </button>
              <span class="business-location">{{ [...new Set(resource.placements.map(p => p.node_name).filter(Boolean))].join('、') || t('位置未确认') }}</span>
              <span :class="['status', resource.discovery_state === 'MISSING' ? 'offline' : resourceStatusClass(resource)]"><i></i>{{ resource.discovery_state === 'MISSING' ? t('已失联') : resourceStatusLabel(resource) }}</span>
              <button v-if="resourcePrimaryAction(resource)" class="secondary" @click="openResourceAction(resource, entry.business)">{{ resourceActionLabel(resourcePrimaryAction(resource)) }}</button>
            </div>
            <button v-if="entry.canExpand" class="link" :aria-expanded="entry.expanded" @click="entry.expanded ? expandedBusinesses.delete(entry.business.id) : expandedBusinesses.add(entry.business.id)">{{ entry.expanded ? t('收起资源') : t('展开其余 ') + (entry.count - businessPreviewSize) + t(' 个资源') }}</button>
            <p v-if="!entry.count" class="muted">{{ servicesLoading ? t('正在读取关联资源…') : resourceLoadError ? t('资源数据未加载') : t('尚无可见资源') }}</p>
          </article>
        </section>
        <div v-else-if="!resourceLoadError" class="card empty compact">
          <h2>{{ businessCatalogQuery.trim() ? t('没有匹配的业务或资源') : t('还没有业务') }}</h2>
          <button v-if="businessCatalogQuery.trim()" class="link" @click="businessCatalogQuery = ''">{{ t('清除搜索') }}</button>
        </div>
      </template>

      <template v-else-if="currentView === 'business-detail' && selectedBusiness">
        <section class="page-heading"><div><button class="back-button" @click="navigate('business')">{{ t('← 业务') }}</button><p>{{ selectedBusiness.description || selectedBusiness.slug }}</p></div><div v-if="canManageWorkspace" class="page-actions"><button class="secondary" @click="openBusinessEdit(selectedBusiness)">{{ t('编辑') }}</button><button @click="addResourceToBusiness(selectedBusiness)">{{ t('添加资源') }}</button></div></section>
        <details v-if="canManageWorkspace" class="business-management card"><summary>{{ t('更多管理操作') }}</summary><p class="muted">{{ t('删除业务只会移除归组和关联，不会删除 Resource。') }}</p><button class="link danger" @click="removeBusiness(selectedBusiness)">{{ t('删除业务') }}</button></details>
        <div v-if="componentsByBusiness[selectedBusiness.slug]?.length" class="resource-toolbar"><input v-model="businessResourceQuery" type="search" :aria-label="t('搜索业务资源')" :placeholder="t('搜索资源、主机、业务或端口')" /></div>
        <section v-if="selectedBusinessResources.length" class="service-list">
          <article v-for="component in selectedBusinessResources" :key="component.id" class="card service-row clickable-row" @click="showResource(component, selectedBusiness)"><span class="database-mark">{{ component.kind === 'postgres' ? 'PG' : component.kind === 'tcp' ? 'TCP' : 'SSH' }}</span><div><strong>{{ resourceDisplayName(component) }}</strong><small>{{ resourceSubtitle(component) }} · {{ resourceContextLabel(component) }}</small></div><div><span>{{ resourceConnectionLabel(component) }}</span><small>{{ t('连接信息') }}</small></div><span :class="['status', resourceStatusClass(component)]"><i></i>{{ resourceStatusLabel(component) }}</span><button v-if="resourcePrimaryAction(component)" @click.stop="openResourceAction(component, selectedBusiness)">{{ resourceActionLabel(resourcePrimaryAction(component)) }}</button><button v-if="canManageWorkspace" class="link danger" @click.stop="unlinkResourceFromBusiness(component, selectedBusiness)">{{ t('移除') }}</button></article>
        </section>
        <div v-else-if="componentsByBusiness[selectedBusiness.slug]?.length" class="card empty compact"><h2>{{ t('没有匹配的资源') }}</h2><p>{{ t('试试其他名称、主机或端口。') }}</p><button class="secondary" @click="businessResourceQuery = ''">{{ t('清除搜索') }}</button></div>
        <div v-else class="card empty"><h2>{{ t('还没有资源') }}</h2><p>{{ t('资源本身不依赖业务存在。') }}</p><button v-if="canManageWorkspace" @click="addResourceToBusiness(selectedBusiness)">{{ t('添加资源') }}</button><button v-else @click="navigate('resources')">{{ t('查看全部资源') }}</button></div>
      </template>

      <template v-else-if="currentView === 'resources'">
        <section class="page-heading"><div class="page-actions">
          <button v-if="discoveryCounts.current" class="secondary" @click="openCandidates('current')">{{ t('待确认服务（{0}）', discoveryCounts.current) }}</button>
          <details v-if="discoveryCounts.history || discoveryCounts.ignored" class="action-menu">
            <summary :aria-label="t('更多资源操作')" :title="t('更多资源操作')">···</summary>
            <div><button @click="openCandidates(discoveryCounts.history ? 'history' : 'ignored')">{{ t('候选记录') }}</button></div>
          </details>
          <button class="link" @click="openResourceDirectory(directory === 'visible' ? 'hidden' : 'visible')">{{ directory === 'visible' ? t('已隐藏（{0}）', directories.hidden.length) : t('返回可见资源') }}</button>
          <button class="secondary" :disabled="servicesLoading" @click="loadBusinessCatalog">{{ servicesLoading ? t('刷新中…') : t('刷新') }}</button>
        </div></section>
        <CLISetupGuide :summary="t('安装 CLI')" />
        <div class="resource-toolbar">
          <input v-model="resourceQuery" type="search" :aria-label="t('搜索资源')" :placeholder="t('搜索资源名、设备、容器、地址或端口')" />
          <button class="resource-tool-button" :class="{ active: resourceFavoriteOnly }" :aria-pressed="resourceFavoriteOnly" @click="resourceFavoriteOnly = !resourceFavoriteOnly">{{ t('空间常用') }}</button>
          <div class="resource-filter-anchor" @keydown.esc="resourceAdvancedOpen = false; filterTrigger?.focus()">
            <button ref="filterTrigger" class="resource-tool-button" :class="{ active: resourceAdvancedOpen || resourceAdvancedCount }" :aria-expanded="resourceAdvancedOpen" aria-controls="resource-advanced-filters" @click="resourceAdvancedOpen = !resourceAdvancedOpen">{{ t('筛选') }} <span v-if="resourceAdvancedCount" class="resource-filter-count">{{ resourceAdvancedCount }}</span></button>
            <div v-if="resourceAdvancedOpen" id="resource-advanced-filters" class="card resource-filter-panel" role="region" :aria-label="t('资源筛选')">
              <label>{{ t('命名状态') }}<select v-model="unnamedOnly"><option :value="false">{{ t('全部') }}</option><option :value="true">{{ t('未命名自动端口') }}</option></select></label>
              <div class="resource-filter-panel-heading"><strong>{{ t('筛选') }}</strong><button class="link" @click="resourceAdvancedOpen = false; filterTrigger?.focus()">{{ t('完成') }}</button></div>
              <label>{{ t('接入方式') }}<select v-model="resourceMethod"><option value="">{{ t('全部方式') }}</option><option value="web">{{ t('网页已启用') }}</option><option value="cli">{{ t('CLI 接入') }}</option></select></label>
              <label>{{ t('连接操作') }}<select v-model="resourceAccessFilter"><option value="all">{{ t('全部') }}</option><option value="accessible">{{ t('有连接操作') }}</option><option value="unavailable">{{ t('无连接操作') }}</option></select></label>
              <label>{{ t('资源类型') }}<select v-model="resourceTypeFilter"><option value="">{{ t('全部类型') }}</option><option value="ssh">SSH</option><option value="postgres">PostgreSQL</option><option value="tcp">TCP</option></select></label>
              <label>{{ t('所属业务') }}<select v-model="resourceBusinessFilter"><option value="">{{ t('全部业务') }}</option><option value="unassigned">{{ t('未归属') }}</option><option v-for="business in businesses" :key="business.id" :value="business.id">{{ business.name }}</option></select></label>
              <label>{{ t('运行状态') }}<select v-model="resourceStatusFilter"><option value="">{{ t('全部状态') }}</option><option value="ONLINE">{{ t('在线') }}</option><option value="OFFLINE">{{ t('离线') }}</option><option value="RUNNING">{{ t('运行中') }}</option><option value="STOPPED">{{ t('已停止') }}</option><option value="UNREACHABLE">{{ t('不可达') }}</option><option value="DEGRADED">{{ t('异常') }}</option><option value="UNKNOWN">{{ t('未知') }}</option></select></label>
            </div>
          </div>
        </div>
        <div class="resource-results"><span>{{ directoryNames[directory] }} {{ t('· 匹配') }} {{ filteredResources.length }} / {{ directories[directory].length }} {{ t('项') }}</span><button v-for="filter in activeLabels" :key="filter.key" type="button" class="resource-filter-chip" :aria-label="t('清除{0}', filter.label)" @click="clearResourceFilter(filter.key)">{{ filter.label }} ×</button><button v-if="activeLabels.length" type="button" class="link" @click="clearResourceFilters">{{ t('清除全部筛选') }}</button></div>
        <div v-if="resourceLoadError" class="card banner" role="alert">{{ t('资源加载失败：') }}{{ displayMessage(resourceLoadError) }} <button class="secondary" @click="loadBusinessCatalog">{{ t('重试') }}</button></div>
        <div v-if="servicesLoading && !resources.length" class="card empty" role="status"><h2>{{ t('正在加载资源…') }}</h2></div>
        <div v-else-if="resourceLoadError && !resources.length" class="card empty"><h2>{{ t('无法显示资源') }}</h2><p>{{ t('请重试加载。') }}</p></div>
        <section v-else-if="filteredResources.length" class="resource-groups">
          <article v-for="device in resourceDevices" :key="device.key" class="card review-device">
            <div class="review-heading-actions">
              <button class="review-device-heading" :disabled="batchDevice === device.key" :aria-expanded="batchDevice === device.key || Boolean(reviewDeviceOpen(device.key))" @click="expandedReviewDevices[device.key] = !reviewDeviceOpen(device.key)">
              <strong>{{ device.title }}</strong>
              <small>{{ device.items.length }} {{ t('项资源') }}</small>
              <span aria-hidden="true">{{ batchDevice === device.key || reviewDeviceOpen(device.key) ? '▾' : '▸' }}</span>
            </button>
              <button v-if="canManageWorkspace" class="link" @click="toggleBatch(device.key)">{{ batchDevice === device.key ? t('退出批量操作') : t('批量操作') }}</button>
            </div>
            <div v-if="batchDevice === device.key" class="batch-tools">
              <label><input type="checkbox" :disabled="!selectableRows.length" :checked="selectableRows.length > 0 && matchedSelection.length === selectableRows.length" :indeterminate="matchedSelection.length > 0 && matchedSelection.length < selectableRows.length" @change="selectedRows = matchedSelection.length === selectableRows.length ? [] : [...selectableRows]" />{{ t('全选本组可选的') }} {{ selectableRows.length }} {{ t('项') }}</label>
              <select v-model="resourceBatchAction" :aria-label="t('批量操作类型')">
                <option disabled value="">{{ t('选择操作') }}</option>
                <option value="favorite">{{ t('加入空间常用') }}</option><option value="unfavorite">{{ t('移出空间常用') }}</option>
                <option value="link">{{ t('加入业务') }}</option><option value="unlink">{{ t('移出业务') }}</option>
                <option v-if="directory === 'visible'" value="hide">{{ t('隐藏') }}</option><option v-else value="restore">{{ t('恢复显示') }}</option>
              </select>
              <select v-if="targetsBusiness" v-model="batchBusinessID" :aria-label="t('目标业务')">
                <option disabled value="">{{ businesses.length ? t('选择业务') : t('当前空间没有业务') }}</option>
                <option v-for="business in businesses" :key="business.id" :value="business.id">{{ business.name }}</option>
              </select>
              <button :disabled="!resourceBatchAction || !matchedSelection.length || workspaceSwitching || (targetsBusiness && !batchBusinessID)" @click="applyResourceBatch(device.title)">{{ t(confirmingBatch ? '确认{0}（{1}）' : '{0}（{1}）', resourceBatchAction ? batchActionLabels[resourceBatchAction] : t('应用'), matchedSelection.length) }}</button>
              <button v-if="confirmingBatch" class="link" @click="confirmingBatch = false">{{ t('取消') }}</button>
              <small v-if="confirmingBatch">{{ t('此次修改对当前工作区成员生效。') }}</small>
            </div>
            <div v-if="batchDevice === device.key || reviewDeviceOpen(device.key)" class="review-endpoints">
              <PortGroup v-for="cluster in (batchDevice === device.key || activeLabels.length || fullReviewDevices[device.key] ? device.groups : device.groups.slice(0, 5))" :key="cluster.key" :group="cluster" :status-label="resourceStatusLabel" :expanded="batchDevice === device.key || Boolean(activeLabels.length)" v-slot="{ resource }">
                <article class="review-endpoint">
                <input v-if="batchDevice === device.key" v-model="selectedRows" type="checkbox" :disabled="pendingReview.has('port:' + resource.id)" :aria-label="t('选择 ') + reviewEndpoint(resource)" :value="'port:' + resource.id" />
                <small v-if="pendingReview.has('port:' + resource.id)" role="status">{{ t('处理中…') }}</small>
                <div>
                  <button class="row-link" @click="showResource(resource)"><strong><span v-if="resource.favorite" :aria-label="t('空间常用')">★ </span>{{ resource.needs_review ? reviewEndpoint(resource) : resourceDisplayName(resource) }}</strong></button>
                  <small>{{ !resource.needs_review && resource.tcp_port ? reviewEndpoint(resource) + ' · ' : '' }}{{ cluster.host ? hostListenerScope(resource) + ' · ' : cluster.total === 1 && resource.container_name ? resource.container_name + ' · ' : '' }}{{ resourceTypeLabel(resource) }} · {{ resourceStatusLabel(resource) }}<template v-if="resource.businesses.length"> · {{ resource.businesses.map(b => b.name).join('、') }}</template></small>
                </div>
                <div v-if="batchDevice !== device.key && !pendingReview.has('port:' + resource.id)" class="review-actions">
                  <button v-if="resourcePrimaryAction(resource)" @click="openResourceAction(resource)">{{ resourceActionLabel(resourcePrimaryAction(resource)) }}</button>
                  <details class="action-menu" @click="($event.target as HTMLElement).closest('button') && ($event.currentTarget as HTMLDetailsElement).removeAttribute('open')">
                    <summary :aria-label="resourceDisplayName(resource) + t(' 更多操作')">···</summary>
                    <div>
                      <button v-if="canManageWorkspace" @click="openBusinessAssignment(resource)">{{ t('归属业务') }}</button>
                      <button v-if="canManageWorkspace" @click="openNaming(resource)">{{ resource.display_label ? t('修改名称') : t('设置名称') }}</button>
                      <button v-if="canManageWorkspace" @click="setResourceFlags(resource, { favorite: !resource.favorite })">{{ resource.favorite ? t('移出空间常用') : t('加入空间常用') }}</button>
                      <button v-if="canManageWorkspace" :disabled="workspaceSwitching" @click="changeReviewRows(['port:' + resource.id], resource.hidden, resourceDisplayName(resource))">{{ resource.hidden ? t('恢复显示') : t('隐藏') }}</button>
                      <button @click="showResource(resource)">{{ t('详情') }}</button>
                    </div>
                  </details>
                </div>
              </article>
              </PortGroup>
              <button v-if="batchDevice !== device.key && !activeLabels.length && device.groups.length > 5" class="link" @click="fullReviewDevices[device.key] = !fullReviewDevices[device.key]">{{ fullReviewDevices[device.key] ? t('只看前 5 个') : t('显示其余 ') + (device.groups.length - 5) + t(' 项') }}</button>
            </div>
          </article>
        </section>
        <div v-else-if="!resources.length" class="card empty">
          <h2>{{ t('还没有资源') }}</h2>
          <template v-if="emptyWorkspace">
            <p>{{ canManageWorkspace ? t('接入服务器并安装 Agent 后，即可发现这台机器上的资源。') : t('请联系空间 Owner 接入第一台服务器。') }}</p>
            <button v-if="canManageWorkspace" @click="openAddServer">{{ t('接入第一台服务器') }}</button>
          </template>
          <template v-else>
            <p>{{ t('可在基础设施查看服务器是否在线，以及 Agent 最近的采集结果。') }}</p>
            <button class="secondary" @click="navigate('servers')">{{ t('查看服务器') }}</button>
          </template>
        </div>
        <div v-else-if="!directories[directory].length" class="card empty">
          <h2>{{ directory === 'hidden' ? t('没有已隐藏的资源') : t('暂无可见资源') }}</h2>
        </div>
        <div v-else class="card empty"><h2>{{ t('没有符合条件的资源') }}</h2><button class="secondary" @click="clearResourceFilters">{{ t('清除筛选') }}</button></div>
      </template>

      <template v-else-if="currentView === 'component-detail' && selectedComponent">
        <section class="detail-heading"><button class="back-button" @click="selectedBusiness ? showBusiness(selectedBusiness) : navigate('resources')">← {{ selectedBusiness?.name || t('资源') }}</button><div class="detail-title resource-detail-title"><div><div><p>{{ resourceSubtitle(selectedComponent) }} · {{ resourceStatusLabel(selectedComponent) }}</p></div></div></div></section>
        <section class="settings-grid">
          <article class="card settings-card resource-connect-card"><h2>{{ t('连接') }}</h2><div v-if="resourcePrimaryAction(selectedComponent)" class="business-service"><span><strong>{{ resourceActionLabel(resourcePrimaryAction(selectedComponent)) }}</strong><small>{{ selectedComponent.location_summary || t('运行位置待确认') }}</small></span><button @click="openResourceAction(selectedComponent, selectedBusiness, resourceDetailNodeID)">{{ resourceActionLabel(resourcePrimaryAction(selectedComponent)) }}</button></div><p v-else class="muted">{{ resourceUnavailableLabel(selectedComponent) }}{{ t('。请检查 Agent、资源运行状态和连接路径。') }}</p><p v-if="selectedComponent.tcp_port" class="muted">{{ t('发现端口不代表已连通；建立 Tunnel 后由 Agent 实际拨号验证。') }}</p></article>
          <article class="card settings-card"><p class="eyebrow">{{ t('访问策略') }}</p><h2>{{ t('访问保护') }}</h2><p class="muted">{{ t('Standard 保持现有登录体验；Protected 和 Sensitive 访问时需 Passkey 验证。更改策略也需要 Passkey。') }}</p><label v-if="canManageWorkspace">{{ t('策略') }}<select :value="resourcePolicies[selectedComponent.id] || 'standard'" @change="onResourcePolicyChange(selectedComponent.id, $event)"><option value="standard">Standard</option><option value="protected">Protected</option><option value="sensitive">Sensitive</option></select></label><p v-else>{{ resourcePolicies[selectedComponent.id] || 'Standard' }}</p></article>
          <article v-if="selectedComponent.kind === 'tcp'" class="card settings-card"><p class="eyebrow">{{ t('HTTP 网页访问') }}</p><h2>{{ t('浏览器访问') }}</h2><p class="muted">{{ httpProfiles[selectedComponent.id] ? t('已启用') : t('未启用') }} · {{ selectedComponent.web_protocol === 'http/1.1' ? t('已检测到 HTTP/1.1') : t('尚未检测到 HTTP/1.1') }}{{ t('。其他 TCP 服务继续使用本地 CLI Tunnel。') }}</p><div class="page-actions"><button v-if="httpProfiles[selectedComponent.id] && selectedComponent.available_actions.includes('tcp')" @click="openHTTPResource(selectedComponent)">{{ t('打开') }}</button><button v-if="selectedComponent.available_actions.includes('tcp')" class="secondary" @click="openResourceCLI(selectedComponent, selectedBusiness)">{{ t('CLI 连接') }}</button><button v-if="httpProfiles[selectedComponent.id] && canManageWorkspace" class="secondary" @click="disableHTTPResource(selectedComponent)">{{ t('停用 Web 访问') }}</button><button v-else-if="!httpProfiles[selectedComponent.id] && canManageWorkspace && selectedComponent.available_actions.includes('tcp') && selectedComponent.web_protocol === 'http/1.1'" @click="enableAndOpenHTTPResource(selectedComponent)">{{ t('启用并打开') }}</button><button v-else-if="!httpProfiles[selectedComponent.id] && canManageWorkspace && selectedComponent.available_actions.includes('tcp')" class="secondary" @click="confirmHTTPResource(selectedComponent)">{{ t('确认 HTTP 并启用') }}</button></div><p v-if="!selectedComponent.available_actions.includes('tcp')" class="muted">{{ t('当前目标不可连接，恢复在线后可打开。') }}</p></article>
          <article class="card settings-card"><p class="eyebrow">{{ t('业务清单') }}</p><h2>{{ t('归属业务') }}</h2><button v-for="business in selectedComponent.businesses" :key="business.id" class="link" @click="showBusiness(businesses.find(item => item.id === business.id) || business)">{{ business.name }}</button><p v-if="!selectedComponent.businesses.length">{{ t('未归属') }}</p><button v-if="canManageWorkspace" class="secondary" @click="openBusinessAssignment(selectedComponent)">{{ t('管理归属') }}</button></article>
          <article class="card settings-card"><h2>{{ t('基本信息') }}</h2><div class="facts"><span>{{ t('类型') }}</span><strong>{{ resourceTypeLabel(selectedComponent) }}</strong><span>{{ t('状态') }}</span><strong>{{ resourceStatusLabel(selectedComponent) }}</strong><span>Workspace</span><strong>{{ activeWorkspace?.name || t('当前 Workspace') }}</strong><span>{{ t('运行位置') }}</span><strong>{{ selectedComponent.location_summary || t('尚未发现') }}<button v-for="placement in selectedComponent.placements.filter((item, index, all) => all.findIndex((other) => other.node_id === item.node_id) === index)" :key="placement.node_id" class="link" @click="openIngressNode(placement.node_id)">{{ t('查看') }} {{ placement.node_name }} →</button></strong><span>{{ t('连接方式') }}</span><strong>{{ selectedComponent.available_actions.map(resourceActionLabel).join(' · ') || t('暂无') }}</strong><span>{{ t('发现状态') }}</span><strong>{{ selectedComponent.discovery_state === 'MISSING' ? t('已失联') : t('已发现') }}{{ selectedComponent.last_discovered_at ? ' · ' + formatTime(selectedComponent.last_discovered_at) : '' }}</strong><span>{{ t('来源') }}</span><strong>{{ selectedComponent.source }}</strong><template v-if="selectedComponent.tcp_port"><span>{{ t('TCP 端口') }}</span><strong>{{ selectedComponent.tcp_port }}</strong><span>{{ t('端口提示') }}</span><strong>{{ selectedComponent.service_hint || t('未知 TCP 服务') }}{{ t('（仅按端口推断）') }}</strong><span>{{ t('协议识别') }}</span><strong>{{ selectedComponent.web_protocol || t('未识别为 HTTP/1.1') }}</strong><span>{{ t('发现依据') }}</span><strong>{{ endpointEvidenceLabel(selectedComponent) }}{{ selectedComponent.listen_address ? ' · ' + selectedComponent.listen_address : '' }}</strong><span>{{ t('容器') }}</span><strong>{{ selectedComponent.container_name || t('无') }}</strong><span>{{ t('镜像') }}</span><strong>{{ selectedComponent.container_image || t('无') }}</strong><span>{{ t('Docker 网络') }}</span><strong>{{ selectedComponent.container_network_mode || t('未记录') }}</strong><span>Compose</span><strong>{{ [selectedComponent.compose_project, selectedComponent.compose_service].filter(Boolean).join(' / ') || t('无') }}</strong></template></div><details class="connection-details"><summary>{{ t('高级信息') }}</summary><div class="facts"><span>Resource ID</span><strong class="mono">{{ selectedComponent.id }}</strong><span>{{ t('标识') }}</span><strong class="mono">{{ selectedComponent.slug }}</strong></div><div v-for="placement in selectedComponent.placements" :key="placement.id" class="facts"><span>Node / Agent</span><strong>{{ placement.node_name }}</strong><span>{{ t('运行状态') }}</span><strong>{{ placement.status }}</strong><span>{{ t('位置记录更新') }}</span><strong>{{ formatTime(placement.updated_at) }}</strong><span>{{ t('连接路径') }}</span><strong>{{ placementDialLabel(placement.dial_strategy) }}</strong><span>Runtime</span><strong>{{ placement.runtime_type }}<template v-if="placement.runtime_ref"> · {{ placement.runtime_ref }}</template></strong><span>Placement ID</span><strong class="mono">{{ placement.id }}</strong></div><p v-if="!selectedComponent.placements.length" class="muted">{{ t('尚无运行位置记录。') }}</p></details></article>
        </section>
        <details v-if="canManageWorkspace" class="card resource-management">
          <summary>{{ t('管理资源') }}</summary>
          <div class="page-actions"><button class="secondary" @click="setResourceFlags(selectedComponent, { favorite: !selectedComponent.favorite })">{{ selectedComponent.favorite ? t('取消收藏') : t('收藏') }}</button><button class="secondary" @click="setResourceFlags(selectedComponent, { hidden: !selectedComponent.hidden })">{{ selectedComponent.hidden ? t('恢复显示') : t('隐藏') }}</button><button class="secondary" @click="openResourceEdit(selectedComponent)">{{ t('编辑') }}</button><button v-if="!selectedComponent.auto_discovered && selectedComponent.source !== 'builtin'" class="danger-button" @click="removeResource(selectedComponent)">{{ t('移除') }}</button></div>
          <p class="muted">{{ t('移除后会停止管理此资源，实际服务和数据将保留。') }}</p>
        </details>
      </template>

      <template v-else-if="currentView === 'servers' || currentView === 'ingress'">
        <section class="page-heading"><div><p>{{ t('查看已接入 Noderivo 的服务器、承载资源和自动发现的访问入口。') }}</p></div><button v-if="canManageWorkspace && currentView === 'servers'" data-testid="add-server" @click="openAddServer">{{ t('＋ 接入服务器') }}</button></section>
        <nav class="detail-tabs" :aria-label="t('基础设施视图')">
          <button :class="{active: currentView === 'servers'}" :aria-pressed="currentView === 'servers'" @click="navigate('servers')">{{ t('服务器') }} <span>{{ nodes.length }}</span></button>
          <button :class="{active: currentView === 'ingress'}" :aria-pressed="currentView === 'ingress'" @click="navigate('ingress')">{{ t('对外入口') }} <span>{{ businessSystems.length }} {{ t('组') }}</span></button>
        </nav>
        <template v-if="currentView === 'servers'">

        <section v-if="overview" class="status-summary card">
          <div><strong>{{ overview.nodes }}</strong><span>{{ t('服务器') }}</span></div>
          <div class="healthy"><strong>{{ overview.online_nodes }}</strong><span>{{ t('状态正常') }}</span></div>
          <div :class="{ warning: overview.offline_nodes }"><strong>{{ overview.offline_nodes }}</strong><span>{{ t('暂时离线') }}</span></div>
          <div :class="{ warning: overview.unknown_nodes }"><strong>{{ overview.unknown_nodes }}</strong><span>{{ t('等待接入') }}</span></div>
        </section>

        <button v-if="problems.length" class="issue-callout" @click="navigate('issues')"><span><strong>{{ problems.length }} {{ t('项需要处理') }}</strong><small>{{ t('查看异常服务器和建议操作') }}</small></span><b>{{ t('查看 →') }}</b></button>

        <div v-if="nodes.length" class="node-filters"><input v-model="nodeQuery" type="search" :placeholder="t('搜索名称、Hostname 或 IP')" /><select v-model="nodeFilter"><option value="all">{{ t('全部服务器') }}</option><option value="traffic-ingress">{{ t('公网入口') }}</option><option value="network-gateway">{{ t('网络连接') }}</option><option value="controller">{{ t('控制服务') }}</option><option value="application">{{ t('应用') }}</option><option value="database">{{ t('数据库') }}</option><option value="protected">{{ t('受保护服务器') }}</option><option value="upgrade">{{ t('Agent 待升级') }}</option></select></div>

        <section class="server-list">
          <div v-if="nodes.length === 0" class="card empty"><div class="empty-icon">＋</div><h2>{{ t('还没有服务器') }}</h2><p>{{ canManageWorkspace ? t('给服务器起个名字，然后在目标机器上安装 Agent。') : t('当前 Workspace 尚未接入服务器；资源仍可从“资源”页查看。') }}</p><button v-if="canManageWorkspace" @click="openAddServer">{{ t('接入服务器') }}</button><button v-else @click="navigate('resources')">{{ t('查看资源') }}</button></div>
          <div v-else-if="filteredNodes.length === 0" class="card empty compact"><h2>{{ t('没有匹配的服务器') }}</h2><p>{{ t('尝试修改搜索内容或筛选条件。') }}</p></div>
          <article v-for="node in filteredNodes" v-else :key="node.id" class="card server-row">
            <button class="server-identity" @click="showDetail(node)"><span :class="['server-state-dot', node.status.toLowerCase()]"></span><span><strong>{{ node.name }}</strong><small v-if="node.hostname && node.hostname !== node.name" class="mono">{{ node.hostname }}</small><small v-else>{{ node.purpose || suggestedPurpose(node) || t('服务器') }}</small></span></button>
            <div class="server-network"><span><small>{{ t('主要地址') }}</small><strong class="mono">{{ node.local_network.primary_address?.address || '—' }}</strong></span><span><small>{{ t('公网来源') }}</small><strong class="mono">{{ node.observed_source?.address || '—' }}</strong></span></div>
            <div class="server-meta"><strong>{{ systemLabel(node) }}</strong><small>{{ freshness(node.local_network.observed_at) }}</small></div>
            <div class="server-state"><span :class="['status', node.status.toLowerCase()]"><i></i>{{ statusLabel(node) }}</span><small>Agent {{ node.agent_version || t('未安装') }}</small><small>{{ nodeResourceCount(node.id) }} {{ t('个资源') }}</small></div>
            <div class="server-primary-action">
              <button v-if="node.status === 'UNKNOWN' && canManageWorkspace" @click="continueInstall(node)">{{ t('继续安装') }}</button>
              <button v-else class="secondary" @click="showDetail(node)">{{ t('查看详情') }}</button>
              <details v-if="canManageWorkspace" class="action-menu"><summary :aria-label="t('更多操作')">···</summary><div><button @click="showDetail(node)">{{ t('查看详情') }}</button><button @click="edit(node)">{{ t('编辑信息') }}</button><button class="danger" @click="removeNode(node)">{{ t('删除服务器') }}</button></div></details>
            </div>
          </article>
        </section>
        </template>
        <section v-else class="ingress-directory" :aria-label="t('对外入口')">
          <input v-if="businessSystems.length" v-model="ingressQuery" type="search" :aria-label="t('搜索对外入口')" :placeholder="t('搜索域名、服务器或上游地址')" />
          <article v-for="group in ingressGroups" :key="group.id" class="card settings-card ingress-group">
            <h2>{{ group.name }}</h2>
            <p v-if="group.name_source === 'manual'" class="mono">{{ group.domains.join(' · ') }}</p>
            <div class="ingress-machines"><span>{{ t('所在服务器') }}</span>
              <button v-for="node in group.nodes" :key="node.id" class="link" @click="showIngressRoutes(node.id)">{{ node.name }}</button>
            </div>
            <details class="business-entrypoints">
              <summary>{{ t('查看路由（') }}{{ group.entry_points.length }} {{ t('个域名）') }}</summary>
              <div v-for="entry in group.entry_points" :key="entry.entry_key">
                <strong>{{ entry.domain }}</strong>
                <span v-if="entry.redirects?.length">{{ t('跳转 →') }} {{ entry.redirects.join(' · ') }}</span>
                <span v-if="entry.upstreams.length">{{ t('代理 →') }} {{ entry.upstreams.join(' · ') }}</span>
                <span v-if="!entry.redirects?.length && !entry.upstreams.length">{{ t('上游未采集') }}</span>
                <small>{{ ingressObservation(entry.entry_key) }}</small>
              </div>
              <button v-if="canManageWorkspace" class="link" @click="editIngressGroup(group)">{{ t('整理入口分组') }}</button>
            </details>
          </article>
          <div v-if="!ingressGroups.length" class="card empty compact">
            <h2>{{ businessSystems.length ? t('没有匹配的对外入口') : t('尚未发现对外入口') }}</h2>
            <button v-if="businessSystems.length" class="secondary" @click="ingressQuery = ''">{{ t('清除搜索') }}</button>
            <p v-else>{{ t('Agent 采集到的反向代理域名和路由会显示在这里。') }}</p>
          </div>
        </section>
      </template>

      <template v-else-if="currentView === 'services'">
        <section class="page-heading">
          <div><button class="back-button" @click="navigate('resources')">{{ t('← 返回资源') }}</button><p>{{ t('按设备查看候选服务，确认是否纳管或关联已有资源。') }}</p></div>
          <button class="secondary" :disabled="servicesLoading" @click="loadBusinessCatalog">{{ servicesLoading ? t('刷新中…') : t('刷新') }}</button>
        </section>
        <div class="resource-access-filters" role="group" :aria-label="t('发现范围')">
          <button v-for="(name, key) in discoveryViews" :key="key" :class="{ active: discoveryView === key }" :aria-pressed="discoveryView === key" @click="openCandidates(key)">{{ name }} ({{ discoveryCounts[key] }})</button>
        </div>
        <div class="discovery-tools">
          <input v-model="discoveryQuery" type="search" :aria-label="t('搜索发现项')" :placeholder="t('搜索设备、名称、地址或端口')" />
          <button v-if="discoveryView === 'ignored'" class="link" @click="openResourceDirectory('hidden')">{{ t('查看已隐藏资源 →') }}</button>
        </div>
        <p v-if="resourceLoadError" class="error" role="alert">{{ t('发现数据加载失败：') }}{{ displayMessage(resourceLoadError) }}</p>
        <p v-if="servicesLoading && !discoveryCounts[discoveryView]" role="status">{{ t('正在读取发现…') }}</p>
        <section v-else-if="discoveryDevices.length" class="resource-groups">
          <article v-for="device in discoveryDevices" :key="device.id" class="card review-device">
            <div class="review-heading-actions">
              <button class="review-device-heading" :disabled="batchDevice === device.id" :aria-expanded="batchDevice === device.id || discoveryDeviceOpen(device.id)" @click="discoveryExpanded[device.id] = !discoveryDeviceOpen(device.id)">
              <strong>{{ device.name }}</strong><small>{{ device.count }} {{ t('项') }}{{ discoveryViews[discoveryView] }}</small><span aria-hidden="true">{{ batchDevice === device.id || discoveryDeviceOpen(device.id) ? '▾' : '▸' }}</span>
            </button>
              <button v-if="canManageWorkspace" class="link" @click="toggleBatch(device.id)">{{ batchDevice === device.id ? t('退出整理') : t('批量整理') }}</button>
            </div>
            <div v-if="batchDevice === device.id" class="batch-tools">
              <label><input type="checkbox" :disabled="!selectableRows.length" :checked="selectableRows.length > 0 && matchedSelection.length === selectableRows.length" :indeterminate="matchedSelection.length > 0 && matchedSelection.length < selectableRows.length" @change="selectedRows = matchedSelection.length === selectableRows.length ? [] : [...selectableRows]" />{{ t('全选本组可选的') }} {{ selectableRows.length }} {{ t('项') }}</label>
              <button :disabled="!matchedSelection.length || workspaceSwitching" @click="changeReviewRows(matchedSelection, restoringBatch, device.name, true)">{{ t(confirmingBatch ? '确认{0}（{1}）' : '{0}（{1}）', restoringBatch ? t('恢复所选') : t('忽略所选'), matchedSelection.length) }}</button>
              <button v-if="confirmingBatch" class="link" @click="confirmingBatch = false">{{ t('取消') }}</button>
              <small v-if="confirmingBatch">{{ t('此次修改对当前工作区成员生效。') }}</small>
            </div>
            <div v-if="batchDevice === device.id || discoveryDeviceOpen(device.id)" class="review-endpoints">
              <article v-for="candidate in device.candidates" :key="'candidate:' + candidate.id" class="review-endpoint">
                <input v-if="batchDevice === device.id" v-model="selectedRows" type="checkbox" :disabled="pendingReview.has('candidate:' + candidate.id)" :aria-label="t('选择 ') + (candidate.suggested_name || candidate.endpoint_host || candidate.id)" :value="'candidate:' + candidate.id" />
                <small v-if="pendingReview.has('candidate:' + candidate.id)" role="status">{{ t('处理中…') }}</small>
                <div>
                  <strong>{{ candidate.suggested_name || candidate.internal_host || candidate.endpoint_host || candidate.type }}</strong>
                  <small>{{ t('候选服务 ·') }} {{ candidate.type === 'postgres' ? 'PostgreSQL' : candidate.type }} · {{ candidate.endpoint_host }} · {{ candidate.endpoint_port }}/TCP · {{ candidate.runtime_type === 'docker' ? t('Docker 容器') : t('系统服务') }}</small>
                  <small>{{ candidateIsCurrent(candidate) ? candidateStatusLabel(candidate.status) : t('历史发现') }} {{ t('· 最近发现') }} {{ formatTime(candidate.last_seen_at) }}</small>
                </div>
                <div v-if="canManageWorkspace && batchDevice !== device.id && !pendingReview.has('candidate:' + candidate.id)" class="review-actions">
                  <button v-if="discoveryView === 'current'" :disabled="!candidateIsCurrent(candidate)" @click="openClassification(candidate)">{{ t('纳入管理') }}</button>
                  <button v-if="discoveryView !== 'ignored'" class="secondary" :disabled="workspaceSwitching" @click="changeReviewRows(['candidate:' + candidate.id], false, candidate.suggested_name || candidate.endpoint_host || candidate.id)">{{ t('忽略') }}</button>
                  <button v-else :disabled="workspaceSwitching" @click="changeReviewRows(['candidate:' + candidate.id], true, candidate.suggested_name || candidate.endpoint_host || candidate.id)">{{ t('恢复') }}</button>
                </div>
              </article>
              <button v-if="batchDevice !== device.id && !discoveryQuery.trim() && device.count > 2" class="link" @click="discoveryFull[device.id] = !discoveryFull[device.id]">{{ discoveryFull[device.id] ? t('收起更多线索') : t('查看其余 ') + (device.count - 2) + t(' 项') }}</button>
            </div>
          </article>
        </section>
        <div v-else-if="!resourceLoadError" class="card empty compact">
          <h2>{{ discoveryCounts[discoveryView] ? t('没有匹配的发现项') : t('暂无{0}项', discoveryViews[discoveryView]) }}</h2>
          <button v-if="discoveryQuery" class="link" @click="discoveryQuery = ''">{{ t('清除搜索') }}</button>
          <p v-else-if="discoveryView === 'current' && discoveryLists.history.length">{{ t('此前的候选记录可在“历史发现”查看。') }}</p>
          <p v-else-if="!discoveryCounts.current && !discoveryCounts.history && !discoveryCounts.ignored">{{ t('当前空间没有候选记录。自动识别的端口可在资源清单中查看。') }}</p>
        </div>
      </template>

      <template v-else-if="currentView === 'issues'">
        <section class="page-heading"><div><p>{{ t('这里会告诉你发生了什么、可能影响什么，以及建议下一步怎么做。') }}</p></div></section>
        <section v-if="problems.length" class="issue-list"><article v-for="problem in problems" :key="problem.id" class="card issue-row"><span :class="['severity-mark', problem.severity.toLowerCase()]">!</span><div><strong>{{ controllerText(problem.message) }}</strong><small>{{ problem.node_name }} · {{ problem.workload_name || problem.resource_key || problemLabel(problem.type) }}</small></div><span>{{ problem.acknowledged_at ? t('已知悉 · 故障仍在') : t('待处理') }}</span><button class="secondary" @click="setProblemAcknowledged(problem)">{{ problem.acknowledged_at ? t('取消知悉') : t('标记已知悉') }}</button><button class="secondary" @click="openProblem(problem)">{{ t('查看服务器') }}</button></article></section>
        <div v-else class="card empty compact"><div class="success-mark">✓</div><h2>{{ t('目前一切正常') }}</h2><p>{{ t('业务运行环境没有发现需要你处理的问题。') }}</p></div>
      </template>

      <template v-else-if="currentView === 'cli-approval'">
        <section class="page-heading"><div><p>{{ t('请确认资源与设备后，使用 Passkey 完成验证。') }}</p></div></section>
        <article class="card settings-card" v-if="cliGrantApproval"><h2>{{ cliGrantApproval.resource_name }}</h2><div class="facts"><span>{{ t('访问策略') }}</span><strong>{{ cliGrantApproval.policy }}</strong><span>{{ t('设备指纹') }}</span><strong class="mono">{{ cliGrantApproval.device_fingerprint }}</strong><span>{{ t('申请有效期') }}</span><strong>{{ new Date(cliGrantApproval.expires_at).toLocaleString() }}</strong></div><p class="muted">{{ t('批准仅适用于此用户、Workspace、Resource 和设备；当前 URL 不包含访问凭据。') }}</p><button :disabled="cliGrantBusy || cliGrantApproval.approved" @click="approveCLIGrantInBrowser">{{ cliGrantApproval.approved ? t('已批准，可返回 CLI') : cliGrantBusy ? t('正在验证…') : t('使用 Passkey 批准') }}</button></article>
        <article v-else class="card empty compact"><p>{{ displayMessage(cliGrantError) || t('正在加载连接申请…') }}</p></article><p v-if="cliGrantApproval && cliGrantError" class="muted" role="alert">{{ displayMessage(cliGrantError) }}</p>
      </template>
      <template v-else-if="currentView === 'workspaces' && activeWorkspace">
        <WorkspaceSettingsPanel :key="activeWorkspace.id" :workspace="activeWorkspace" :nodes="nodes" :user-id="identity?.id" @renamed="workspaceRenamed" @ownership-changed="loadWorkspaces" />
      </template>
      <template v-else-if="currentView === 'platform' && identity?.role === 'admin'">
        <section class="page-heading"><div><p>{{ t('管理此 Controller 的账号、工作空间和邮件服务。') }}</p></div></section>
        <div class="resource-access-filters" role="group" :aria-label="t('平台管理内容')"><button :aria-pressed="platformTab === 'spaces'" :class="{active: platformTab === 'spaces'}" @click="platformTab = 'spaces'">{{ t('空间') }}</button><button :aria-pressed="platformTab === 'users'" :class="{active: platformTab === 'users'}" @click="platformTab = 'users'">{{ t('用户') }}</button><button :aria-pressed="platformTab === 'mail'" :class="{active: platformTab === 'mail'}" @click="platformTab = 'mail'">{{ t('邮件服务') }}</button></div>
        <PlatformMail v-if="platformTab === 'mail'" @options="accountOptions = $event" />
        <PlatformWorkspaces v-else-if="platformTab === 'spaces'" v-model:creating="showCreateSpace" :user-id="identity.id" :users="accountUsers" @deleted="onSpaceDeleted" @created="onSpaceCreated" @changed="loadWorkspaces" />
        <section v-else class="settings-grid">
          <article v-if="identity?.role === 'admin'" class="card settings-card"><p class="eyebrow">{{ t('用户') }}</p><h2>{{ t('创建用户') }}</h2><form @submit.prevent="createAccount"><label>{{ t('用户名') }}<input v-model="newAccount.username" maxlength="100" required /></label><label>{{ t('邮箱（可选）') }}<input v-model="newAccount.email" type="email" maxlength="254" autocomplete="email" /></label><label>{{ t('初始密码') }}<input v-model="newAccount.password" type="password" autocomplete="new-password" minlength="8" maxlength="72" required /></label><button>{{ t('创建账号') }}</button></form></article>
          <article v-if="identity?.role === 'admin'" class="card settings-card"><p class="eyebrow">{{ t('用户') }}</p><h2>{{ t('用户管理') }}</h2><div v-for="user in accountUsers" :key="user.id" class="business-service"><span><strong>{{ user.username }}</strong><small>{{ user.role === 'admin' ? t('平台管理员') : t('普通用户') }} · {{ user.status === 'active' ? t('启用') : t('已禁用') }}<template v-if="user.email"> · {{ user.email }}</template></small></span><template v-if="user.role === 'user'"><label>{{ t('邮箱') }}<input v-model="accountEmails[user.id]" type="email" maxlength="254" /></label><button class="secondary" @click="saveAccountEmail(user)">{{ t('保存邮箱') }}</button><button class="secondary" @click="toggleAccount(user)">{{ user.status === 'active' ? t('禁用') : t('启用') }}</button><form v-if="freezeID === user.id" class="ws-form" @submit.prevent="toggleAccount(user,true)"><label>{{ t('紧急停用原因') }}<input required maxlength="500" v-model="freezeReason" /></label><button :disabled="!freezeReason.trim()">{{ t('立即停用并撤销全部连接') }}</button><button type="button" class="link" @click="freezeID = ''">{{ t('取消') }}</button></form><button class="link" @click="resetUserID = user.id; resetPasswordValue = ''">{{ t('重置密码') }}</button></template></div><form v-if="resetUserID" @submit.prevent="resetAccountPassword"><label>{{ t('新密码') }}<input v-model="resetPasswordValue" type="password" autocomplete="new-password" minlength="8" maxlength="72" required /></label><button>{{ t('确认重置') }}</button><button type="button" class="secondary" @click="resetUserID = ''">{{ t('取消') }}</button></form></article>
        </section>
      </template>
      <template v-else-if="currentView === 'settings'">
        <section class="settings-grid account-security">
          <article class="card settings-card"><h2>{{ t('账户登录') }}</h2><p>{{ identity?.username }} · {{ identity?.role === 'admin' ? t('平台管理员') : t('普通用户') }}</p><details><summary>{{ t('修改登录密码') }}</summary><form @submit.prevent="changeOwnPassword"><label>{{ t('当前密码') }}<input v-model="passwordForm.current" type="password" autocomplete="current-password" required /></label><label>{{ t('新密码') }}<input v-model="passwordForm.next" type="password" autocomplete="new-password" minlength="8" maxlength="72" required /></label><button>{{ t('保存并退出所有登录') }}</button></form><p class="muted">{{ t('修改后，现有 Console 会话和 CLI Token 会失效。') }}</p></details></article>
          <RecoveryEmail v-if="recoveryStatus || recoveryStatusError" :key="identity?.id" :status="recoveryStatus" :enabled="accountOptions.recovery" :load-error="recoveryStatusError" @refresh="loadRecoveryEmail" />
          <article class="card settings-card"><h2>{{ t('通行密钥（Passkey）') }}</h2><p class="muted">{{ t('访问受保护资源、批准其 CLI 连接或更改资源保护策略时，用设备解锁或安全密钥确认身份。日常密码登录可照常使用。') }}</p><p v-if="keysLoading" role="status">{{ t('正在读取通行密钥…') }}</p><p v-else-if="keysError" class="error" role="alert">{{ t('读取失败：') }}{{ displayMessage(keysError) }}</p><p v-else>{{ passkeys.length ? t('已添加 {0} 把密钥', passkeys.length) : t('尚未添加通行密钥') }}</p><div v-for="key in passkeys" :key="key.id" class="business-service"><span><strong>{{ key.name }}</strong><small>{{ t('添加于') }} {{ new Date(key.created_at).toLocaleString() }}</small></span><button class="secondary" :disabled="passkeyBusy" @click="removePasskey(key.id)">{{ t('撤销') }}</button></div><details v-if="!keysLoading && !keysError"><summary>{{ t('添加通行密钥') }}</summary><form @submit.prevent="addPasskey"><label>{{ t('密钥名称') }}<input :placeholder="t('例如：我的手机')" v-model="passkeyForm.name" maxlength="100" autocomplete="off" required /></label><label>{{ t('当前密码') }}<input v-model="passkeyForm.password" type="password" autocomplete="current-password" required /></label><button :disabled="passkeyBusy">{{ passkeyBusy ? t('正在验证…') : t('添加 Passkey') }}</button></form></details><p v-if="passkeyMessage" class="muted" role="status">{{ displayMessage(passkeyMessage) }}</p></article>
          <article v-if="recoveryCodes.length" class="card settings-card"><h2>{{ t('保存账户恢复码') }}</h2><p>{{ t('以下恢复码只显示这一次。请离线保存；每个只能使用一次。恢复会撤销所有 Passkey 和受保护连接。') }}</p><pre class="mono">{{ recoveryCodes.join('\n') }}</pre><button class="secondary" @click="recoveryCodes = []">{{ t('我已保存，关闭') }}</button></article>
          <article v-if="passkeys.length" class="card settings-card"><details><summary>{{ t('丢失通行密钥？使用恢复码') }}</summary><p class="muted">{{ t('使用密码和一次性恢复码重置全部 Passkey。恢复本身不授权访问受保护资源。') }}</p><form @submit.prevent="recoverPasskeys"><label>{{ t('当前密码') }}<input v-model="recoveryForm.password" type="password" autocomplete="current-password" required /></label><label>{{ t('一次性恢复码') }}<input v-model="recoveryForm.code" autocomplete="off" minlength="32" required /></label><button class="secondary" :disabled="passkeyBusy">{{ t('重置全部通行密钥') }}</button></form></details></article>
          <article v-if="activeWorkspace" class="card settings-card"><h2>{{ t('当前空间的最近连接') }}</h2><p>{{ activeWorkspace.name }}</p><p v-if="auditsLoading" role="status">{{ t('正在读取连接记录…') }}</p><p v-else-if="auditsError" class="error" role="alert">{{ displayMessage(auditsError) }}</p><div v-for="audit in accountAudits" :key="audit.id" class="business-service"><span><strong>{{ audit.resource_name || t('资源') }} · {{ audit.action }}</strong><small>{{ audit.user_name }} · {{ audit.status }} · {{ formatTime(audit.started_at) }}</small></span></div><p v-if="!auditsLoading && !auditsError && !accountAudits.length" class="muted">{{ t('还没有连接记录。') }}</p></article>
        </section>
      </template>

      <template v-else-if="detailNode">
        <section class="detail-heading"><button class="back-button" @click="navigate(nodeReturnView)">{{ t('← 返回{0}', nodeReturnView === 'ingress' ? t('对外入口') : t('服务器')) }}</button><div class="detail-title"><div><span :class="['server-state-dot large', detailNode.status.toLowerCase()]"></span><div><p>{{ detailNode.os || t('等待 Agent 上报系统信息') }}</p></div></div><div class="page-actions"><button v-if="canManageWorkspace" :disabled="reportRefreshing || !detailNode.agent_control_online" @click="refreshNodeReport">{{ reportRefreshing ? t('采集中…') : t('立即采集') }}</button><button class="secondary" :disabled="detailLoading" @click="refreshDetail">{{ detailLoading ? t('刷新中…') : t('刷新页面') }}</button></div></div><p v-if="reportRefreshMessage" :class="reportRefreshError ? 'error' : 'muted'" role="status">{{ displayMessage(reportRefreshMessage) }}</p><p class="muted">{{ t('最近 Docker 采集：') }}{{ detailNode.docker_last_attempt_at ? formatTime(detailNode.docker_last_attempt_at) : t('尚未采集') }}</p></section>
        <nav class="detail-tabs"><button :class="{ active: detailTab === 'overview' }" @click="detailTab = 'overview'">{{ t('概览') }}</button><button :class="{ active: detailTab === 'services' }" @click="detailTab = 'services'">{{ t('资源') }} <span>{{ detailResources.length }}</span></button><button :class="{ active: detailTab === 'containers' }" @click="detailTab = 'containers'">{{ t('容器') }} <span>{{ detailContainers.length }}</span></button><button :class="{ active: detailTab === 'impact' }" @click="detailTab = 'impact'">{{ t('依赖与影响') }}</button><button :class="{ active: detailTab === 'history' }" @click="detailTab = 'history'">{{ t('变化记录') }}</button><button :class="{ active: detailTab === 'settings' }" @click="detailTab = 'settings'">{{ t('高级设置') }}</button></nav>

        <div v-if="detailLoading" class="page-loading">{{ t('正在读取服务器状态…') }}</div>
        <template v-else-if="detailTab === 'overview'">
          <section class="identity-network-grid">
            <article class="card profile-card"><div class="section-heading"><div><p class="eyebrow">{{ t('身份信息') }}</p><h2>{{ t('身份') }}</h2></div></div><div class="facts inventory-facts"><span>{{ t('服务器名称') }}</span><strong>{{ detailNode.name }}</strong><span>Hostname</span><strong class="copy-value"><code>{{ detailNode.hostname || t('尚未上报') }}</code><button v-if="detailNode.hostname" class="link" @click="copyInventory('hostname', detailNode.hostname)">{{ inventoryCopied === 'hostname' ? t('已复制 ✓') : t('复制') }}</button></strong><span>Machine ID</span><strong class="mono">{{ machineIDSummary(detailNode.identity.machine_id) }}</strong></div></article>
            <article class="card profile-card"><div class="section-heading"><div><h2>{{ t('系统') }}</h2></div></div><div class="facts inventory-facts"><span>{{ t('操作系统') }}</span><strong>{{ [detailNode.os, detailNode.os_version].filter(Boolean).join(' ') || t('尚未上报') }}</strong><span>{{ t('架构') }}</span><strong>{{ detailNode.architecture || '—' }}</strong><span>{{ t('CPU / 内存') }}</span><strong>{{ detailNode.cpu_cores ? `${detailNode.cpu_cores} Core` : '—' }} · {{ detailNode.memory_total ? formatBytes(detailNode.memory_total) : '—' }}</strong></div></article>
          </section>
          <section class="card network-card"><div class="section-heading"><div><p class="eyebrow">{{ t('网络清单') }}</p><h2>{{ t('网络') }}</h2></div><span :class="{ stale: detailNode.status === 'OFFLINE' }">{{ freshness(detailNode.local_network.observed_at) }}</span></div><div class="network-summary"><div><small>{{ t('主要地址') }}</small><strong class="copy-value"><code>{{ addressWithPrefix(detailNode.local_network.primary_address) }}</code><button v-if="detailNode.local_network.primary_address" class="link" @click="copyInventory('local', detailNode.local_network.primary_address.address)">{{ inventoryCopied === 'local' ? t('已复制 ✓') : t('复制') }}</button></strong><span>{{ t('由默认路由接口等本机 evidence 确定，不表示唯一私网 IP。') }}</span><span v-if="detailNode.local_network.changed_at">{{ freshness(detailNode.local_network.changed_at, t('最近变化')) }}</span></div><div><small>{{ t('公网来源 IP') }}</small><strong class="copy-value"><code>{{ detailNode.observed_source?.address || t('尚未观测') }}</code><button v-if="detailNode.observed_source" class="link" @click="copyInventory('observed', detailNode.observed_source.address)">{{ inventoryCopied === 'observed' ? t('已复制 ✓') : t('复制') }}</button></strong><span>{{ t('Noderivo 公网入口观察到的 Agent 连接来源；可能是服务器公网地址，也可能是 NAT、VPN 或代理出口。') }}</span><span v-if="detailNode.observed_source">{{ freshness(detailNode.observed_source.observed_at, t('最后观测')) }} · {{ freshness(detailNode.observed_source.changed_at, t('最近变化')) }}</span></div></div><details class="network-interfaces"><summary>{{ t('网络接口（{0}）', detailNode.local_network.interfaces.length) }}</summary><div v-for="item in detailNode.local_network.interfaces" :key="item.name" class="network-interface"><div><strong class="mono">{{ item.name }}</strong><span>{{ item.state === 'up' ? t('已启用') : item.state === 'down' ? t('未启用') : t('状态未知') }}<template v-if="item.default_route"> {{ t('· 默认路由') }}</template></span></div><code>{{ item.addresses.map((address) => `${address.address}/${address.prefix}`).join(' · ') || t('无地址') }}</code></div></details></section>
          <section class="detail-grid">
            <article class="card detail-card agent-card">
              <div><p class="eyebrow">AGENT</p><h2>{{ agentStatusLabel(detailNode) }}</h2><p class="mono muted">{{ detailNode.agent_version || t('尚未安装') }}</p></div>
              <div v-if="detailNode.agent_upgrade_status && !['SUCCEEDED','FAILED'].includes(detailNode.agent_upgrade_status)" class="upgrade-progress">{{ t('升级中 ·') }} {{ detailNode.agent_upgrade_status }}</div>
              <div v-else-if="detailNode.agent_upgrade_status === 'FAILED'" class="upgrade-actions"><span class="upgrade-failed">{{ t('升级失败 ·') }} {{ detailNode.agent_upgrade_error || 'unknown' }}</span><button v-if="canManageWorkspace && detailNode.agent_upgrade_available" @click="upgradeAgent(detailNode)">{{ t('重试升级') }}</button><button v-if="canManageWorkspace" class="secondary" @click="continueInstall(detailNode)">{{ t('重新安装 Agent') }}</button></div>
              <button v-else-if="canManageWorkspace && detailNode.agent_upgrade_available" @click="upgradeAgent(detailNode)">{{ t('远程升级 Agent') }}</button>
              <button v-else-if="canManageWorkspace && (!detailNode.agent_version || !detailNode.agent_control_online)" @click="continueInstall(detailNode)">{{ detailNode.agent_version ? t('重新安装 Agent') : t('继续安装 Agent') }}</button>
              <span v-else-if="detailNode.agent_version === detailNode.latest_agent_version" class="current-release">{{ t('已是最新版') }}</span>
              <p v-if="detailNode.agent_upgrade_status === 'FAILED'" class="muted">{{ t('远程升级失败时，请在目标服务器重新运行安装向导；旧安装可能没有可用的 root updater。') }}</p>
              <p v-else-if="detailNode.agent_version && !detailNode.agent_control_online" class="muted">{{ t('Agent 未连接，无法远程升级。请在目标服务器重新运行安装向导。') }}</p>
              <p v-else-if="detailNode.agent_version && detailNode.agent_version !== detailNode.latest_agent_version && !detailNode.agent_upgrade_available" class="muted">{{ t('此服务器不支持远程升级；当前仅支持 Linux amd64。请在目标服务器重新运行安装向导。') }}</p>
              <button v-if="canManageWorkspace && detailNode.agent_version && detailNode.agent_control_online && detailNode.agent_version !== detailNode.latest_agent_version && !detailNode.agent_upgrade_available" class="secondary" @click="continueInstall(detailNode)">{{ t('重新安装 Agent') }}</button>
            </article>
            <article class="card detail-card">
              <p class="eyebrow">{{ t('系统') }}</p><h2>{{ detailNode.hostname || detailNode.name }}</h2>
              <p>{{ detailNode.architecture || '—' }} · {{ detailNode.cpu_cores || '—' }} CPU · {{ detailNode.memory_total ? formatBytes(detailNode.memory_total) : '—' }}</p>
              <p :class="detailNode.docker_error_code && detailNode.docker_last_success_at ? 'stale' : 'muted'">Docker：{{ dockerState(detailNode) }}</p>
              <p v-if="detailNode.docker_error_code === 'DOCKER_PERMISSION_DENIED'" class="muted">{{ t('如果 Agent 早于 Docker 安装，旧安装可能缺少 socket 权限。远程升级只能更新程序，无法修改这台机器已有的系统权限。') }}</p>
              <details v-if="detailNode.docker_error_code === 'DOCKER_PERMISSION_DENIED'">
                <summary>{{ t('查看一次性修复方法') }}</summary>
                <p>{{ t('确认') }} <code>/var/run/docker.sock</code> {{ t('属于') }} <code>docker</code> {{ t('组后，在目标服务器执行：') }}</p>
                <code class="mono">{{ dockerAccessRepairCommand }}</code>
                <button class="link" @click="copyInventory('docker-repair', dockerAccessRepairCommand)">{{ inventoryCopied === 'docker-repair' ? t('已复制 ✓') : t('复制命令') }}</button>
                <p>{{ t('Rootless Docker 或自定义 socket 需要按实际路径配置权限。') }}</p>
              </details>
              <p v-else-if="detailNode.docker_error_code === 'DOCKER_API_INCOMPATIBLE'" class="muted">{{ t('可以尝试远程升级 Agent；如果仍失败，请检查 Docker API 与 socket 配置。') }}</p>
            </article>
          </section>
          <section class="card hosted-resources-card"><div class="section-heading"><div><p class="eyebrow">{{ t('资源清单') }}</p><h2>{{ t('承载资源') }}</h2></div><span>{{ detailResources.length }} {{ t('项') }}</span></div><div v-if="detailResources.length" class="hosting-list"><PortGroup v-for="cluster in detailPortGroups" :key="cluster.key" :group="cluster" :status-label="resourceStatusLabel"  v-slot="{ resource }">
<div class="clickable-row" @click="showResource(resource, null, detailNode?.id || '')"><span><strong>{{ resource.needs_review ? reviewEndpoint(resource) : resourceDisplayName(resource) }}</strong><small><template v-if="cluster.host">{{ hostListenerContext(resource) }} · </template>{{ resourceTypeLabel(resource) }} · {{ resourceStatusLabel(resource) }}</small></span><button v-if="resourcePrimaryAction(resource)" @click.stop="openServerResourceAction(resource)">{{ serverResourceActionLabel(resource) }}</button><span v-else class="muted">{{ t('暂不可连接') }}</span></div>
</PortGroup></div><p v-else class="muted hosting-empty">{{ t('尚无已纳管资源。') }}</p></section>
          <section class="profile-grid">
            <article class="card profile-card"><div class="section-heading"><div><h2>{{ t('服务器用途') }}</h2></div><button v-if="canManageWorkspace" class="link" @click="edit(detailNode)">{{ t('补充说明') }}</button></div><p class="purpose-text">{{ detailNode.purpose || suggestedPurpose(detailNode) || t('Agent 完成采集后会自动生成用途建议。') }}</p><div class="profile-facts"><span>{{ environmentLabel(detailNode.environment) }}</span><span>{{ criticalityLabel(detailNode.criticality) }}</span><span :class="{ protected: detailNode.effective_protected }">{{ detailNode.effective_protected ? t('已保护') : t('未保护') }}</span></div><div class="role-list"><div v-for="role in detailNode.roles" :key="role.key" :class="['role-item', { hidden: role.state === 'hidden' }]"><div><strong>{{ roleLabel(role) }}</strong><span>{{ role.source === 'manual' ? t('人工补充') : t('自动识别 · {0}', role.confidence === 'high' ? t('高可信度') : t('中等可信度')) }}</span><small>{{ role.evidence.map(controllerText).join(locale === 'en' ? '; ' : '；') }}</small></div><div v-if="canManageWorkspace && role.source === 'inferred'" class="role-actions"><button v-if="role.state !== 'confirmed'" class="link" @click="setRoleState(detailNode, role.key, 'confirmed')">{{ t('确认') }}</button><button class="link" @click="setRoleState(detailNode, role.key, role.state === 'hidden' ? 'confirmed' : 'hidden')">{{ role.state === 'hidden' ? t('恢复') : t('隐藏') }}</button></div><button v-else-if="canManageWorkspace" class="link danger" @click="removeManualRole(detailNode, role.label)">{{ t('移除') }}</button></div></div><form v-if="canManageWorkspace" class="manual-role" @submit.prevent="addManualRole(detailNode)"><input v-model="newManualRole" maxlength="50" :placeholder="t('补充系统无法识别的业务角色')" /><button class="secondary">{{ t('添加') }}</button></form></article>
            <article class="card profile-card"><div class="section-heading"><div><h2>{{ t('当前承载') }}</h2></div><span>{{ detailNode.hosting.length }} {{ t('项') }}</span></div><div v-if="detailNode.hosting.length" class="hosting-groups"><section v-for="group in groupedHosting(detailNode)" :key="group.category"><h3>{{ hostingCategoryLabel(group.category) }}</h3><div class="hosting-list"><div v-for="item in group.items" :key="`${item.kind}:${item.name}`"><span><strong>{{ item.name }}</strong><small>{{ item.kind === 'compose' ? controllerText(item.detail) : item.detail }}</small></span><span :class="['status', item.status === 'RUNNING' ? 'online' : 'unknown']"><i></i>{{ item.status === 'RUNNING' ? t('运行中') : item.status }}</span></div></div></section></div><p v-else class="muted hosting-empty">{{ t('尚未发现服务或 Compose 项目。') }}</p></article>
          </section>
          <section v-if="detailNode.ingress_routes?.length" ref="ingressSection" tabindex="-1" class="card ingress-card"><div class="section-heading"><div><p class="eyebrow">{{ t('公开路由') }}</p><h2>{{ t('对外入口') }}</h2></div><span>{{ t('Agent 自动发现') }}</span></div><div class="ingress-list"><div v-for="route in detailNode.ingress_routes" :key="`${route.source}:${route.key}`"><div><strong v-for="domain in route.domains" :key="domain">{{ domain }}</strong><small>{{ route.source.toUpperCase() }} · {{ route.instance === 'host' ? t('宿主机') : route.instance.slice(0, 12) }} · {{ route.route_id || t('路由') }} · {{ route.listeners.join(' · ') || t('监听未知') }}<template v-if="route.resource_id"> · Resource {{ route.resource_id.slice(0, 8) }}</template></small><small>{{ route.discovery_status === 'current' ? t('当前发现') : t('历史发现，状态未知') }} · {{ formatTime(route.last_seen_at) }}<template v-if="route.discovery_error"> · {{ route.discovery_error }}</template></small><small>{{ route.tls_enabled ? 'HTTPS' : t('HTTP / TLS 未确认') }} {{ t('· 证书') }} {{ route.discovery_status === 'current' ? (route.tls?.status || 'unknown') : 'unknown' }}<template v-if="route.tls?.days_remaining !== undefined"> {{ t('· 剩余') }} {{ route.tls.days_remaining }} {{ t('天') }}</template><template v-if="route.tls?.expires_at"> {{ t('· 到期') }} {{ formatTime(route.tls.expires_at) }}</template></small><small v-if="route.tls">{{ route.tls.error_code || t('证书校验通过') }}<template v-if="route.tls.checked_at"> {{ t('· 检查') }} {{ formatTime(route.tls.checked_at) }}</template><template v-if="route.tls.network_view"> · {{ route.tls.network_view }} {{ route.tls.connect_address }}</template></small></div><span class="route-arrow">→</span><div><strong class="mono">{{ route.upstreams.join(' · ') || t('本机内容') }}</strong><small>{{ t('反向代理上游') }}</small></div></div></div></section>
          <section v-if="detailMetrics" class="card metrics-card"><div class="section-heading"><div><p class="eyebrow">{{ t('当前用量') }}</p><h2>{{ t('资源使用') }}</h2></div><span v-if="detailMetrics.stale" class="stale">{{ t('数据已过期') }}</span></div><div class="metric-grid"><div><small>CPU</small><strong>{{ formatPercent(detailMetrics.cpu_usage_percent) }}</strong></div><div><small>{{ t('内存') }}</small><strong>{{ formatPercent(detailMetrics.memory_usage_percent) }}</strong><span>{{ formatBytes(detailMetrics.memory_used) }} / {{ formatBytes(detailMetrics.memory_total) }}</span></div><div><small>Load</small><strong>{{ detailMetrics.load_1.toFixed(2) }}</strong><span>{{ detailMetrics.load_5.toFixed(2) }} / {{ detailMetrics.load_15.toFixed(2) }}</span></div></div><div class="disk-list"><div v-for="disk in detailMetrics.disks" :key="disk.mount_point"><span class="mono">{{ disk.mount_point }}</span><strong>{{ formatPercent(disk.usage_percent) }}</strong><small>{{ formatBytes(disk.used) }} / {{ formatBytes(disk.total) }}</small></div></div></section>
          <p v-else class="card inline-empty">{{ t('尚未收到资源数据，Agent 上线后会自动显示。') }}</p>
        </template>

        <template v-else-if="detailTab === 'services'">
          <div v-if="detailResources.length" class="machine-filters">
            <input v-model="machineResourceFilter.query" type="search" :aria-label="t('搜索机器资源')" :placeholder="t('搜索资源、容器、业务或端口')" />
            <select v-model="machineResourceFilter.type" :aria-label="t('资源类型')"><option value="">{{ t('全部类型') }}</option><option v-for="type in machineResourceTypes" :key="type" :value="type">{{ displayMessage(type) }}</option></select>
            <select v-model="machineResourceFilter.status" :aria-label="t('资源状态')"><option value="">{{ t('全部状态') }}</option><option v-for="status in machineResourceStatuses" :key="status" :value="status">{{ resourceStatusValueLabel(status) }}</option></select>
            <small role="status">{{ t('匹配') }} {{ matchingMachineResources.length }} / {{ detailResources.length }} {{ t('项') }}</small>
            <button v-if="machineResourceFilter.query || machineResourceFilter.type || machineResourceFilter.status" class="link" @click="clearMachineResources">{{ t('清除筛选') }}</button>
          </div>
          <section v-if="matchingMachineResources.length" class="service-list"><PortGroup v-for="cluster in matchingMachineGroups" :key="cluster.key" :group="cluster" :status-label="resourceStatusLabel" :expanded="Boolean(machineResourceFilter.query.trim() || machineResourceFilter.type || machineResourceFilter.status)" v-slot="{ resource }">
<article class="card service-row clickable-row" @click="showResource(resource, null, detailNode?.id || '')"><span class="database-mark">{{ resource.kind === 'postgres' ? 'PG' : resource.kind === 'tcp' ? 'TCP' : 'SSH' }}</span><div><strong>{{ resource.needs_review ? reviewEndpoint(resource) : resourceDisplayName(resource) }}</strong><small><template v-if="cluster.host">{{ hostListenerContext(resource) }} · </template>{{ resourceSubtitle(resource) }}</small></div><div><span>{{ resource.businesses.map((item) => item.name).join(' · ') || t('未归属') }}</span><button v-if="canManageWorkspace" class="link" @click.stop="openBusinessAssignment(resource)">{{ t('归属业务') }}</button><small v-else>{{ t('归属业务') }}</small></div><span :class="['status', resourceStatusClass(resource)]"><i></i>{{ resourceStatusLabel(resource) }}</span><button v-if="resourcePrimaryAction(resource)" @click.stop="openServerResourceAction(resource)">{{ serverResourceActionLabel(resource) }}</button></article>
</PortGroup></section>
          <p v-else-if="detailResources.length" class="card inline-empty">{{ t('没有匹配的资源') }}</p>
          <div v-else class="card empty compact"><div class="empty-icon">⌁</div><h2>{{ t('没有已纳管资源') }}</h2><p>{{ t('新发现的运行对象可以在“发现”中添加为资源。') }}</p></div>
        </template>

        <template v-else-if="detailTab === 'containers'">
          <div v-if="detailContainers.length" class="machine-filters">
            <input v-model="machineContainerFilter.query" type="search" :aria-label="t('搜索机器容器')" :placeholder="t('搜索容器名、ID、镜像、服务或端口')" />
            <select v-model="machineContainerFilter.project" :aria-label="t('Compose 项目')"><option value="">{{ t('全部项目') }}</option><option v-for="project in machineProjects" :key="project" :value="project ? 'project:' + project : 'standalone'">{{ project || t('独立容器') }}</option></select>
            <select v-model="machineContainerFilter.status" :aria-label="t('容器状态')"><option value="">{{ t('全部状态') }}</option><option v-for="state in machineContainerStates" :key="state" :value="state">{{ displayMessage(state) }}</option></select>
            <small role="status">{{ t('匹配') }} {{ matchingMachineContainers.length }} / {{ detailContainers.length }} {{ t('个容器') }}</small>
            <button v-if="machineContainerFilter.query || machineContainerFilter.project || machineContainerFilter.status" class="link" @click="clearMachineContainers">{{ t('清除筛选') }}</button>
          </div>
          <details v-if="nodeListeners.length" class="card settings-card"><summary>{{ t('宿主机监听（{0}）', nodeListeners.length) }}</summary>
            <div v-for="resource in nodeListeners" :key="resource.id" class="business-service"><span><strong>{{ resourceDisplayName(resource) }}</strong><small>{{ hostListenerContext(resource) || endpointOrigin(resource) }}</small></span><button class="link" @click="showResource(resource)">{{ t('查看入口') }}</button></div>
          </details>
          <section v-if="matchingMachineContainers.length" class="container-list"><article v-for="container in matchingMachineContainers" :key="container.id" class="card container-row"><div><strong>{{ container.name || container.container_id.slice(0, 12) }}</strong><small>{{ container.image }}</small></div><span :class="['status', container.state === 'running' && !container.stale ? 'online' : 'offline']"><i></i>{{ displayMessage(containerState(container)) }}</span><div><span>{{ container.compose_project || t('独立容器') }}</span><small>{{ container.compose_service || '—' }}</small></div><button class="secondary" @click="openContainerDetail(container)">{{ t('查看详情') }}</button></article></section>
          <p v-else-if="detailContainers.length" class="card inline-empty">{{ t('没有匹配的容器') }}</p>
          <div v-else class="card empty compact"><h2>{{ t('当前没有发现容器') }}</h2><p>{{ t('Agent 发现的 Docker 容器会显示在这里。') }}</p></div>
        </template>

        <template v-else-if="detailTab === 'impact'">
          <section class="impact-layout"><article :class="['card', 'impact-summary', detailNode.impact.risk.toLowerCase()]"><p class="eyebrow">{{ t('已知影响') }}</p><h2>{{ t('下线风险：') }}{{ impactRiskLabel(detailNode.impact.risk) }}</h2><p>{{ t('该报告仅使用 Noderivo 当前已采集的事实，不会把未知关系假装成已确认依赖。') }}</p></article><article class="card impact-card"><h2>{{ t('已确认的影响') }}</h2><div class="impact-list"><div v-for="item in detailNode.impact.known" :key="`${item.label}:${item.evidence}`"><span :class="['impact-severity', item.severity.toLowerCase()]">{{ item.severity === 'CRITICAL' ? t('严重') : item.severity === 'WARNING' ? t('注意') : t('信息') }}</span><p><strong>{{ controllerText(item.label) }}</strong><small>{{ item.evidence.split('；').map(controllerText).join(locale === 'en' ? '; ' : '；') }}</small></p></div></div></article><article class="card impact-card unknown-card"><h2>{{ t('当前无法判断') }}</h2><ul><li v-for="item in detailNode.impact.unknowns" :key="item">{{ displayMessage(item) }}</li></ul><p>{{ t('这些项目需要未来增加配置与依赖采集后才能确认。') }}</p></article></section>
        </template>

        <template v-else-if="detailTab === 'history'">
          <section v-if="detailEvents.length" class="card event-timeline"><div v-for="event in detailEvents" :key="`${event.occurred_at}:${event.resource_type}:${event.resource_name}:${event.event_type}`"><time>{{ formatTime(event.occurred_at) }}</time><i></i><p><strong>{{ eventLabel(event.event_type) }} · {{ event.resource_name }}</strong><small>{{ controllerText(event.detail) }}</small></p></div></section><div v-else class="card empty compact"><h2>{{ t('还没有变化记录') }}</h2><p>{{ t('服务、容器和 Agent 状态发生变化后会出现在这里。') }}</p></div>
        </template>

        <template v-else>
          <section class="settings-grid"><article class="card settings-card"><h2>{{ t('服务器信息') }}</h2><div class="facts"><span>{{ t('名称') }}</span><strong>{{ detailNode.name }}</strong><span>{{ t('人工 IP 备注') }}</span><strong>{{ detailNode.ip_address || t('未设置') }}</strong><span>{{ t('区域') }}</span><strong>{{ detailNode.region || t('未设置') }}</strong><span>{{ t('服务商') }}</span><strong>{{ detailNode.provider || t('未设置') }}</strong><span>{{ t('负责人') }}</span><strong>{{ detailNode.owner || t('未设置') }}</strong></div><button v-if="canManageWorkspace" class="secondary" @click="edit(detailNode)">{{ t('编辑信息与用途') }}</button></article><article class="card settings-card"><p class="eyebrow">{{ t('技术标识') }}</p><h2>{{ t('高级信息') }}</h2><div class="facts"><span>Node ID</span><strong class="copy-value mono">{{ detailNode.id }}<button class="link" @click="copyInventory('node-id', detailNode.id)">{{ inventoryCopied === 'node-id' ? t('已复制 ✓') : t('复制') }}</button></strong><span>Machine ID</span><strong class="mono">{{ detailNode.identity.machine_id || t('尚未上报') }}</strong></div></article><article class="card settings-card"><h2>{{ t('Agent 接入') }}</h2><p>{{ t('状态：') }}{{ statusLabel(detailNode) }} · Control {{ detailNode.agent_control_online ? t('已连接') : t('未连接') }}<br>{{ t('版本：') }}{{ detailNode.agent_version || t('尚未安装') }}<br>{{ freshness(detailNode.last_seen_at, t('最后在线')) }}</p><button v-if="canManageWorkspace" @click="issueToken(detailNode)">{{ t('重新安装 Agent') }}</button><button v-if="canManageWorkspace" class="link danger setting-danger" @click="revokeToken(detailNode)">{{ t('撤销 Agent Token') }}</button></article><article v-if="canManageWorkspace" class="card settings-card danger-zone"><p class="eyebrow">{{ t('移除管理') }}</p><h2>{{ t('停止管理此服务器') }}</h2><p>{{ t('只删除 Noderivo 中的记录和 Token，不会停止服务器、Agent、容器或任何业务服务。') }}</p><p v-if="detailNode.effective_protected" class="protected-notice">{{ t('该节点承载关键角色，删除前将要求输入节点名称确认。') }}</p><button class="danger-button" @click="removeNode(detailNode)">{{ t('从 Noderivo 移除') }}</button></article></section>
        </template>
      </template>
      <section v-if="reviewNotices.length && (currentView === 'services' || currentView === 'resources')" class="review-results" :aria-label="t('整理结果')">
        <div class="review-messages" aria-live="polite" aria-relevant="additions">
          <div v-for="notice in (reviewHistoryOpen ? reviewNotices : reviewNotices.slice(0, 1))" :key="notice.id" class="review-notice">
            <span>{{ notice.text }}</span>
            <button v-if="notice.undo" class="link" @click="changeReviewRows([notice.undo], true, t('刚隐藏或忽略的条目'))">{{ t('撤销') }}</button>
            <button class="link" :aria-label="t('关闭这条提示')" @click="dismissReviewNotice(notice.id)">×</button>
          </div>
        </div>
        <button v-if="reviewNotices.length > 1" class="link review-history" :aria-expanded="reviewHistoryOpen" @click="reviewHistoryOpen = !reviewHistoryOpen">{{ reviewHistoryOpen ? t('收起') : t('较早的结果（{0}）', reviewNotices.length - 1) }}</button>
      </section>
    </main>
  </div>

  <div v-if="nodeDialogOpen" class="modal-backdrop onboarding-backdrop">
    <section class="modal onboarding card" role="dialog" aria-modal="true" aria-labelledby="onboarding-title" data-testid="server-onboarding">
      <button class="close" :aria-label="t('关闭')" @click="closeNodeDialog()">×</button>
      <div v-if="!editingID" class="steps" :aria-label="t('安装进度')">
        <span :class="{ active: onboardingStep === 'form', done: onboardingStep !== 'form' }"><i>1</i>{{ t('服务器信息') }}</span>
        <b></b>
        <span :class="{ active: onboardingStep === 'install', done: ['waiting','online'].includes(onboardingStep) }"><i>2</i>{{ t('安装 Agent') }}</span>
        <b></b>
        <span :class="{ active: ['waiting','online'].includes(onboardingStep), done: onboardingStep === 'online' }"><i>3</i>{{ t('等待上线') }}</span>
      </div>

      <form v-if="onboardingStep === 'form'" @submit.prevent="saveNode">
        <p class="eyebrow">{{ editingID ? 'EDIT SERVER' : 'ADD SERVER' }}</p>
        <h2 id="onboarding-title">{{ editingID ? t('编辑服务器') : t('添加服务器') }}</h2>
        <p class="muted">{{ t('给服务器起一个容易识别的名称，下一步会生成安装命令。') }}</p>
        <label>{{ t('服务器名称 *') }}<input v-model="form.name" maxlength="100" :placeholder="t('例如：日本生产服务器')" required autofocus /></label>
        <details class="advanced-fields" :open="Boolean(editingID)"><summary>{{ editingID ? t('用途和管理信息') : t('补充服务器信息（可选）') }}</summary><div class="field-grid"><label>{{ t('IP 地址') }}<input v-model="form.ip_address" placeholder="10.0.0.12" /></label><label>{{ t('区域') }}<input v-model="form.region" maxlength="100" :placeholder="t('东京')" /></label><label>{{ t('服务商') }}<input v-model="form.provider" maxlength="100" placeholder="Alibaba Cloud" /></label><label>{{ t('环境') }}<select v-model="form.environment"><option :value="null">{{ t('自动/未设置') }}</option><option value="production">{{ t('生产') }}</option><option value="staging">{{ t('预发布') }}</option><option value="development">{{ t('开发') }}</option><option value="infrastructure">{{ t('基础设施') }}</option></select></label><label>{{ t('重要程度') }}<select v-model="form.criticality"><option value="NORMAL">{{ t('普通') }}</option><option value="IMPORTANT">{{ t('重要') }}</option><option value="CRITICAL">{{ t('核心') }}</option></select></label><label>{{ t('保护策略') }}<select v-model="form.protection_mode"><option value="AUTO">{{ t('按系统识别自动保护') }}</option><option value="PROTECTED">{{ t('始终保护') }}</option><option value="UNPROTECTED">{{ t('不保护') }}</option></select></label><label class="wide">{{ t('用途说明') }}<textarea v-model="form.purpose" maxlength="500" rows="3" :placeholder="t('不填写时使用系统自动生成的用途说明')"></textarea></label><label class="wide">{{ t('负责人') }}<input v-model="form.owner" maxlength="100" :placeholder="t('姓名或团队（可选）')" /></label></div></details>
        <div class="form-actions right"><button type="button" class="secondary" @click="closeNodeDialog(true)">{{ t('取消') }}</button><button data-testid="save-server" :disabled="busy">{{ busy ? t('正在创建…') : (editingID ? t('保存修改') : t('继续安装 Agent')) }}</button></div>
      </form>

      <div v-else-if="onboardingStep === 'install'" data-testid="install-agent-step">
        <p class="eyebrow">{{ t('安装 Agent') }}</p><h2 id="onboarding-title">{{ t('在 {0} 上安装 Agent', tokenNodeName) }}</h2>
        <p class="muted">{{ t('在目标服务器终端运行下面的命令。普通用户如有 sudo 权限，系统会先提示输入管理员密码；随后按提示粘贴 Agent Token。') }}</p>
        <div class="secret-block"><div><span>{{ t('一次性显示的 Agent Token') }}</span><button class="link" data-testid="copy-token" @click="copyToken">{{ tokenCopied ? t('已复制 ✓') : t('复制 Token') }}</button></div><code>{{ revealedToken }}</code></div>
        <div class="command-block"><div><span>{{ t('安装命令') }}</span><button class="link" data-testid="copy-install-command" @click="copyInstallCommand">{{ commandCopied ? t('已复制 ✓') : t('复制命令') }}</button></div><code>{{ installCommand }}</code></div>
        <ol class="install-notes"><li>{{ t('在目标服务器终端运行安装命令') }}</li><li>{{ t('出现提示后粘贴上面的 Token') }}</li><li>{{ t('安装完成后返回这里等待连接') }}</li></ol>
        <div class="form-actions right"><button type="button" class="secondary" @click="closeNodeDialog()">{{ t('稍后安装') }}</button><button data-testid="wait-for-agent" @click="waitForAgent">{{ t('我已运行，等待连接') }}</button></div>
      </div>

      <div v-else-if="onboardingStep === 'waiting'" class="connection-state" data-testid="waiting-for-agent">
        <div class="pulse"><i></i></div><p class="eyebrow">{{ t('等待 Agent 上线') }}</p><h2 id="onboarding-title">{{ t('正在等待') }} {{ tokenNodeName }}</h2>
        <p class="muted">{{ t('Agent 启动后通常会在几秒内连接。可以关闭此窗口，服务器状态会继续自动刷新。') }}</p>
        <div class="waiting-checks"><span class="done">{{ t('✓ 服务器记录已创建') }}</span><span class="done">{{ t('✓ Agent Token 已签发') }}</span><span>{{ t('● 等待首次心跳') }}</span></div>
        <button class="secondary" @click="onboardingStep = 'install'">{{ t('返回查看安装信息') }}</button>
      </div>

      <div v-else class="connection-state success" data-testid="agent-online">
        <div class="success-mark">✓</div><p class="eyebrow">{{ t('Agent 已上线') }}</p><h2 id="onboarding-title">{{ setupNode?.name }} {{ t('已上线') }}</h2>
        <p class="muted">{{ t('系统信息、资源指标和 Docker 容器已开始采集。') }}</p>
        <button @click="viewConnectedNode">{{ t('查看服务器详情') }}</button>
      </div>
    </section>
  </div>

  <div v-if="revealedToken && !nodeDialogOpen" class="modal-backdrop">
    <section class="modal card" role="dialog" aria-modal="true" aria-labelledby="token-title" data-testid="token-modal">
      <p class="eyebrow">{{ t('Agent 令牌') }}</p><h2 id="token-title">{{ tokenNodeName }}</h2>
      <p>{{ t('该 Token 只显示一次，请立即保存到目标服务器的 Agent 配置中。') }}</p>
      <pre>{{ revealedToken }}</pre>
      <div class="form-actions"><button type="button" data-testid="copy-token" @click="copyToken">{{ tokenCopied ? t('已复制') : t('复制 Token') }}</button><button type="button" class="secondary" @click="closeToken">{{ t('我已保存') }}</button></div>
    </section>
  </div>

  <div v-if="connectChoice" class="modal-backdrop top">
    <section class="modal card" role="dialog" aria-modal="true" aria-labelledby="connect-choice-title">
      <button class="close" :aria-label="t('关闭')" @click="connectChoice = null">×</button>
      <p class="eyebrow">{{ t('目标') }}</p><h2 id="connect-choice-title">{{ t('选择连接目标') }}</h2>
      <p>{{ t('该 Resource 有多个运行位置，请选择要连接的服务器。') }}</p>
      <div v-for="placement in connectChoice.placements" :key="placement.id" class="business-service">
        <span><strong>{{ placement.node_name }}</strong><small>{{ environmentLabel(nodes.find((node) => node.id === placement.node_id)?.environment || null) }} · {{ placement.status === 'RUNNING' ? t('运行中') : t('状态待确认') }}</small></span>
        <button @click="openCapability(connectChoice.business, connectChoice.component, connectChoice.capability, placement.node_id, placement.id)">{{ t('连接') }}</button>
      </div>
    </section>
  </div>

  <div v-if="connectPlan" class="modal-backdrop top">
    <section class="modal card" role="dialog" aria-modal="true" aria-labelledby="connect-title">
      <button class="close" :aria-label="t('关闭')" @click="connectPlan = null">×</button>
      <p class="eyebrow">{{ t('安全连接') }}</p><h2 id="connect-title">{{ t('连接') }} {{ resourceDisplayName(connectPlan.component) }}</h2>
      <p><strong>{{ resourceActionLabel(connectPlan.capability.type) }}</strong> {{ t('· 运行于') }} {{ connectPlan.placement.node_name }}</p>
      <div class="form-actions">
        <button type="button" @click="copyConnectCommand(connectCommand)">{{ connectCopied ? t('连接命令已复制') : t('复制连接命令') }}</button>
      </div>
      <p v-if="connectCopyError" class="error" role="alert">{{ displayMessage(connectCopyError) }}</p>
      <CLISetupGuide :summary="t('首次使用 CLI？安装与登录')" />
      <div class="command-block primary-command">
        <div><strong>{{ t('建立连接') }}</strong></div>
        <code>{{ connectCommand }}</code>
      </div>
      <p class="muted">{{ t('在终端运行命令，看到连接就绪后保持窗口打开。') }}</p>
      <p><strong>{{ t('使用本地客户端') }}</strong></p>
      <p v-if="connectPlan.capability.type === 'postgres'">{{ t('打开 PostgreSQL 客户端，填写数据库名和数据库账号。') }}</p>
      <p v-else-if="connectPlan.capability.type === 'ssh'">{{ t('打开 SSH 客户端，使用目标机器的用户名和认证方式。') }}</p>
      <p v-else>{{ t('打开对应的 TCP 服务客户端。') }}</p>
      <div class="client-hint">
        <div><span>{{ t('主机') }}</span><strong class="mono">127.0.0.1</strong></div>
        <div><span>{{ t('本地端口') }}</span><strong>{{ t('查看终端输出') }}</strong></div>
      </div>
      <details class="connection-details"><summary>{{ t('高级信息') }}</summary><div class="facts"><span>{{ t('服务器') }}</span><strong>{{ connectPlan.placement.node_name }}</strong><span>{{ t('运行方式') }}</span><strong>{{ connectPlan.placement.runtime_type }}</strong><span>{{ t('安全通道') }}</span><strong>Noderivo Relay</strong></div></details>
    </section>
  </div>

  <div v-if="classificationCandidate" class="modal-backdrop top">
    <form class="modal classification-modal card" role="dialog" aria-modal="true" aria-labelledby="classification-title" @submit.prevent="classifyCandidate">
      <button class="close" type="button" :aria-label="t('关闭')" @click="classificationCandidate = null">×</button>
      <p class="eyebrow">{{ t('发现的资源') }}</p><h2 id="classification-title">{{ t('纳入管理') }}</h2>
      <div class="classification-evidence"><strong>{{ classificationCandidate.type === 'postgres' ? 'PostgreSQL' : classificationCandidate.type }}</strong><span>{{ classificationCandidate.suggested_name || t('发现的资源') }}</span><small>{{ classificationCandidate.node_name }} · {{ classificationCandidate.runtime_type === 'docker' ? t('Docker 容器') : t('系统服务') }} · {{ classificationCandidate.endpoint_port }}{{ t('/TCP；最后发现于') }} {{ formatTime(classificationCandidate.last_seen_at) }}。</small></div>

      <div class="classification-mode"><label><input v-model="classificationForm.mode" type="radio" value="new" /> {{ t('作为独立资源') }}</label><label><input v-model="classificationForm.mode" type="radio" value="existing" /> {{ t('关联到同一现有资源') }}</label></div>
      <template v-if="classificationForm.mode === 'new'">
        <label>{{ t('资源名称 *') }}<input v-model="classificationForm.name" maxlength="100" :placeholder="t('例如：生产数据库')" required @input="updateClassificationName" /></label><input v-model="classificationForm.slug" type="hidden" />
        <p class="muted">{{ t('类型、运行位置和连接方式由 Noderivo 自动识别。') }}</p>
      </template>
      <label v-else>{{ t('已有资源 *') }}<select v-model="classificationForm.componentID" required @change="selectExistingComponent"><option value="">{{ t('请选择') }}</option><option v-for="component in componentOptions" :key="component.id" :value="component.id">{{ resourceDisplayName(component) }} · {{ resourceTypeLabel(component) }} · {{ component.location_summary }}</option></select><small>{{ t('只有确认这是同一资源的另一运行位置时才关联；相同名称、类型或端口不足以证明身份。') }}</small></label>

      <fieldset class="business-selector"><legend>{{ t('关联业务（可选、可多选）') }}</legend><label v-for="business in businesses" :key="business.id"><input v-model="classificationForm.businessIDs" type="checkbox" :value="business.id" /> <span>{{ business.name }}</span></label><p v-if="!businesses.length" class="muted">{{ t('暂时没有业务，可以先纳入管理，之后再整理。') }}</p></fieldset>

      <section class="classification-preview">
        <p class="eyebrow">{{ t('确认后将形成') }}</p>
        <div class="facts"><span>{{ t('资源') }}</span><strong>{{ classificationForm.mode === 'new' ? (classificationForm.name || '—') : (selectedClassificationComponent?.name || '—') }}</strong><span>{{ t('业务') }}</span><strong>{{ businesses.filter((item) => classificationForm.businessIDs.includes(item.id)).map((item) => item.name).join('、') || t('未归属') }}</strong><span>{{ t('操作') }}</span><strong>{{ classificationCandidate.type === 'postgres' ? 'PostgreSQL' : classificationCandidate.type }}</strong><span>{{ t('运行位置') }}</span><strong>{{ classificationCandidate.node_name }} · {{ classificationCandidate.runtime_type }}</strong></div>
      </section>
      <div class="form-actions right"><button type="button" class="secondary" @click="classificationCandidate = null">{{ t('取消') }}</button><button :disabled="classificationSaving || !candidateIsCurrent(classificationCandidate) || (classificationForm.mode === 'existing' ? !classificationForm.componentID : !classificationForm.name || !classificationForm.slug)">{{ classificationSaving ? t('正在纳入…') : t('确认纳入管理') }}</button></div>
    </form>
  </div>

  <div v-if="businessDialogOpen" class="modal-backdrop top">
    <form class="modal card" role="dialog" aria-modal="true" aria-labelledby="business-title" @submit.prevent="createBusiness">
      <button class="close" type="button" :aria-label="t('关闭')" @click="businessDialogOpen = false">×</button>
      <p class="eyebrow">{{ t('业务') }}</p><h2 id="business-title">{{ editingBusinessSlug ? t('编辑业务') : t('添加业务') }}</h2>
      <p class="muted">{{ t('业务只是整理资源的方式，不影响资源独立存在。') }}</p>
      <label>{{ t('业务名称 *') }}<input v-model="businessForm.name" maxlength="100" :placeholder="t('例如：ExampleApp')" required autofocus /></label>
      <label>{{ t('业务标识 *') }}<input v-model="businessForm.slug" maxlength="63" pattern="[a-z0-9][a-z0-9-]*" :placeholder="t('例如：exampleapp')" required /></label>
      <label>{{ t('说明（可选）') }}<textarea v-model="businessForm.description" maxlength="500" rows="3" :placeholder="t('这套业务是做什么的？')"></textarea></label>
      <p class="muted">{{ t('标识用于 CLI：') }}<span class="mono">noderivo resources {{ businessForm.slug || 'business' }}</span></p>
      <div class="form-actions right"><button type="button" class="secondary" @click="businessDialogOpen = false">{{ t('取消') }}</button><button :disabled="businessSaving">{{ businessSaving ? t('正在保存…') : (editingBusinessSlug ? t('保存') : t('创建业务')) }}</button></div>
    </form>
  </div>

  <div v-if="assignmentResource" class="modal-backdrop top">
    <form class="modal card" role="dialog" aria-modal="true" aria-labelledby="assignment-heading" @submit.prevent="saveBusinessAssignment">
      <h2 id="assignment-heading">{{ t('归属业务') }}</h2>
      <p>{{ resourceDisplayName(assignmentResource) }} · {{ assignmentResource.tcp_port ? reviewEndpoint(assignmentResource) : assignmentResource.location_summary }}</p>
      <fieldset v-if="businesses.length" class="business-selector" :disabled="assignmentSaving">
        <legend>{{ t('选择此资源所属的业务（可多选）') }}</legend>
        <label v-for="business in businesses" :key="business.id"><input v-model="assignmentIDs" type="checkbox" :value="business.id" /><span>{{ business.name }}</span></label>
      </fieldset>
      <p v-else>{{ t('当前空间还没有业务，可在「业务」页添加。') }}</p>
      <p v-if="assignmentError" class="error" role="alert">{{ displayMessage(assignmentError) }}</p>
      <div class="form-actions right"><button type="button" class="secondary" :disabled="assignmentSaving" @click="assignmentResource = null">{{ t('取消') }}</button><button :disabled="!assignmentChanged || assignmentSaving">{{ assignmentSaving ? t('保存中…') : t('保存归属') }}</button></div>
    </form>
  </div>

  <div v-if="resourcePickerOpen && resourcePickerBusiness" class="modal-backdrop top">
    <form class="modal card" role="dialog" aria-modal="true" aria-labelledby="resource-picker-title" @submit.prevent="saveResourcePicker">
      <button class="close" type="button" :aria-label="t('关闭')" @click="resourcePickerOpen = false">×</button>
      <p class="eyebrow">{{ t('添加资源') }}</p><h2 id="resource-picker-title">{{ t('添加资源到') }} {{ resourcePickerBusiness.name }}</h2>
      <label>{{ t('搜索') }}<input v-model="resourcePickerQuery" type="search" :placeholder="t('按名称、类型或位置搜索')" autofocus /></label>
      <fieldset class="business-selector resource-picker"><legend>{{ t('选择已有资源（可多选）') }}</legend><label v-for="resource in resourcePickerOptions" :key="resource.id" :class="{ disabled: resource.businesses.some((item) => item.id === resourcePickerBusiness?.id) }"><input v-model="resourcePickerIDs" type="checkbox" :value="resource.id" :disabled="resource.businesses.some((item) => item.id === resourcePickerBusiness?.id)" /><span><strong>{{ resourceDisplayName(resource) }}</strong><small>{{ resourceTypeLabel(resource) }} · {{ resourceConnectionLabel(resource) }} · {{ resourceContextLabel(resource) }}<template v-if="resource.businesses.some((item) => item.id === resourcePickerBusiness?.id)"> {{ t('· 已关联') }}</template></small></span></label><p v-if="!resourcePickerOptions.length" class="muted">{{ t('没有符合条件的资源。') }}</p></fieldset>
      <p class="muted">{{ t('这里只关联已有资源，不会创建或复制资源。') }}</p>
      <div class="form-actions right"><button type="button" class="secondary" @click="resourcePickerOpen = false">{{ t('取消') }}</button><button :disabled="resourcePickerSaving || !resourcePickerIDs.length">{{ resourcePickerSaving ? t('正在添加…') : t('添加 ({0})', resourcePickerIDs.length) }}</button></div>
    </form>
  </div>

  <div v-if="namingResource" class="modal-backdrop top">
    <form class="modal card" role="dialog" aria-modal="true" aria-labelledby="label-heading" @submit.prevent="saveLabel">
      <h2 id="label-heading">{{ namingResource.display_label ? t('修改名称') : t('设置名称') }}</h2>
      <p>{{ endpointOrigin(namingResource) }}</p>
      <label>{{ t('显示名称') }}<input v-model="displayLabel" autofocus maxlength="100" :required="!namingResource.display_label" :placeholder="t('例如：订单后台')" /></label>
      <template v-if="namingResource.display_label">
        <button type="button" class="link" :disabled="savingLabel || !displayLabel" @click="displayLabel = ''">{{ t('清除显示名') }}</button>
        <p v-if="!displayLabel.trim()" class="muted">{{ t('保存后恢复默认名称，仍可通过设备、地址或端口找到此资源。') }}</p>
      </template>
      <p class="muted">{{ t('CLI 标识：') }}{{ namingResource.slug }}</p>
      <p v-if="labelError" class="error" role="alert">{{ displayMessage(labelError) }}</p>
      <div class="form-actions right"><button type="button" class="secondary" :disabled="savingLabel" @click="namingResource = null">{{ t('取消') }}</button><button :disabled="savingLabel || (!namingResource.display_label && !displayLabel.trim())">{{ t('保存') }}</button></div>
    </form>
  </div>
  <div v-if="resourceDialogOpen" class="modal-backdrop top">
    <form class="modal card" role="dialog" aria-modal="true" aria-labelledby="resource-edit-title" @submit.prevent="saveResource">
      <button class="close" type="button" :aria-label="t('关闭')" @click="resourceDialogOpen = false">×</button>
      <p class="eyebrow">{{ t('资源') }}</p><h2 id="resource-edit-title">{{ t('编辑资源') }}</h2>
      <label>{{ t('名称 *') }}<input v-model="resourceForm.name" maxlength="100" required /></label>
      <label>{{ t('标识 *') }}<input v-model="resourceForm.slug" maxlength="63" pattern="[a-z0-9][a-z0-9-]*" required /></label>
      <fieldset class="business-selector"><legend>{{ t('关联业务（可选、可多选）') }}</legend><label v-for="business in businesses" :key="business.id"><input v-model="resourceForm.businessIDs" type="checkbox" :value="business.id" /> <span>{{ business.name }}</span></label></fieldset>
      <p class="muted">{{ t('连接地址、Node、Agent、类型和运行位置由系统管理，不能在这里修改。') }}</p>
      <div class="form-actions right"><button type="button" class="secondary" @click="resourceDialogOpen = false">{{ t('取消') }}</button><button :disabled="resourceSaving">{{ resourceSaving ? t('正在保存…') : t('保存') }}</button></div>
    </form>
  </div>

  <div v-if="selectedContainer" class="modal-backdrop top">
    <section class="modal card" role="dialog" aria-modal="true" aria-labelledby="container-title">
      <button class="close" :aria-label="t('关闭')" @click="selectedContainer = null">×</button>
      <p class="eyebrow">{{ t('容器详情') }}</p><h2 id="container-title">{{ selectedContainer.name }}</h2>
      <p class="mono muted">{{ selectedContainer.container_id }}</p>
      <div class="facts"><span>Image</span><strong>{{ selectedContainer.image }}</strong><span>State</span><strong>{{ selectedContainer.state }} · {{ selectedContainer.status }}</strong><span>Health</span><strong>{{ selectedContainer.details_collected_at ? (selectedContainer.health_status || t('未配置健康检查')) : '—' }}</strong><span>Restarts / Exit</span><strong>{{ selectedContainer.details_collected_at ? selectedContainer.restart_count : '—' }} / {{ selectedContainer.exit_code ?? '—' }}</strong><span>Compose</span><strong>{{ selectedContainer.compose_project || '—' }}<template v-if="selectedContainer.compose_service"> / {{ selectedContainer.compose_service }}</template></strong><span>{{ t('详情采样') }}</span><strong>{{ selectedContainer.details_collected_at || t('详情读取失败或尚未采集') }}</strong></div>
      <h3>{{ t('容器访问入口') }}</h3><p v-if="!containerEndpoints.length" class="muted">{{ t('暂未发现 TCP 端口。容器声明端口或 Agent 能读取的监听端口会自动出现在这里。') }}</p><div v-else v-for="endpoint in containerEndpoints" :key="endpoint.id" class="business-service"><span><strong>{{ endpoint.needs_review ? reviewEndpoint(endpoint) : resourceDisplayName(endpoint) + ' · ' + endpoint.tcp_port + '/TCP' }}</strong><small>{{ endpoint.needs_review ? t('用途待确认') : t('已收录资源') }} · {{ endpointEvidenceLabel(endpoint) }} · {{ resourceStatusLabel(endpoint) }}</small></span><button v-if="resourcePrimaryAction(endpoint)" @click="selectedContainer = null; openResourceAction(endpoint)">{{ resourceActionLabel(resourcePrimaryAction(endpoint)) }}</button><button class="secondary" @click="selectedContainer = null; showResource(endpoint)">{{ t('资源详情') }}</button></div>
      <h3>Docker Ports</h3><p v-if="!selectedContainer.ports?.length" class="muted">{{ t('没有发布端口。') }}</p><ul v-else class="ports"><li v-for="port in selectedContainer.ports" :key="formatPort(port)" class="mono">{{ formatPort(port) }}</li></ul>
    </section>
  </div>
</template>
