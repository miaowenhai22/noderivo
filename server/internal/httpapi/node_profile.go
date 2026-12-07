package httpapi

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
)

type inferredRole struct {
	key        string
	label      string
	confidence string
	evidence   []string
}

var protectedRole = map[string]bool{
	"traffic-ingress": true,
	"controller":      true,
	"database":        true,
}

func (a *API) enrichNode(ctx context.Context, node *domain.Node) error {
	a.setNodeStatus(node)
	services, err := a.store.ListServices(ctx, node.ID)
	if err != nil {
		return err
	}
	containers, err := a.store.ListNodeContainers(ctx, node.ID, 200, 0)
	if err != nil {
		return err
	}
	projects, err := a.store.ListNodeComposeProjects(ctx, node.ID)
	if err != nil {
		return err
	}
	systemServices, err := a.store.ListNodeSystemServices(ctx, node.ID)
	if err != nil {
		return err
	}
	ingressRoutes, err := a.store.ListNodeIngressRoutes(ctx, node.ID)
	if err != nil {
		return err
	}

	roles := inferNodeRoles(services, containers, projects, systemServices)
	overrides := node.RoleOverrides
	if overrides == nil {
		overrides = map[string]string{}
	}
	node.Roles = make([]domain.NodeRole, 0, len(roles)+len(node.ManualRoles))
	visibleLabels := make([]string, 0, len(roles))
	autoProtected := false
	for _, role := range roles {
		state := "suggested"
		if overrides[role.key] == "confirmed" {
			state = "confirmed"
		}
		if overrides[role.key] == "hidden" {
			state = "hidden"
		}
		node.Roles = append(node.Roles, domain.NodeRole{Key: role.key, Label: role.label, Source: "inferred", Confidence: role.confidence, State: state, Evidence: role.evidence})
		if state != "hidden" {
			visibleLabels = append(visibleLabels, role.label)
			autoProtected = autoProtected || protectedRole[role.key]
		}
	}
	for _, label := range node.ManualRoles {
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		node.Roles = append(node.Roles, domain.NodeRole{Key: "manual:" + label, Label: label, Source: "manual", Confidence: "confirmed", State: "confirmed", Evidence: []string{"由管理员补充"}})
		visibleLabels = append(visibleLabels, label)
	}
	node.Hosting = hostedResources(services, containers, projects, systemServices)
	for i := range ingressRoutes {
		if node.Status != "ONLINE" || time.Since(ingressRoutes[i].LastSeenAt) > a.dataStaleThreshold {
			ingressRoutes[i].DiscoveryStatus = "stale"
		}
		if ingressRoutes[i].DiscoveryStatus != "current" && ingressRoutes[i].TLS != nil {
			ingressRoutes[i].TLS.Status = "unknown"
			ingressRoutes[i].TLS.ErrorCode = "DISCOVERY_STALE"
		}
	}
	node.IngressRoutes = ingressRoutes
	node.SuggestedPurpose = suggestedPurpose(node.Environment, visibleLabels)
	node.Impact = assessImpact(node.Roles, services, containers, projects, ingressRoutes)
	switch node.ProtectionMode {
	case "PROTECTED":
		node.EffectiveProtected = true
	case "UNPROTECTED":
		node.EffectiveProtected = false
	default:
		node.EffectiveProtected = autoProtected || node.Criticality == "CRITICAL"
	}
	return nil
}

func inferNodeRoles(services []domain.Service, containers []domain.Container, projects []domain.ComposeProject, systemServices []domain.SystemService) []inferredRole {
	result := map[string]*inferredRole{}
	add := func(key, label, confidence, evidence string) {
		if current, ok := result[key]; ok {
			if !contains(current.evidence, evidence) {
				current.evidence = append(current.evidence, evidence)
			}
			if confidence == "high" {
				current.confidence = confidence
			}
			return
		}
		result[key] = &inferredRole{key: key, label: label, confidence: confidence, evidence: []string{evidence}}
	}
	for _, service := range services {
		if service.Status == "STOPPED" {
			continue
		}
		if service.Type == "postgres" {
			add("database", "数据库节点", "high", fmt.Sprintf("发现 PostgreSQL 服务 %s", service.Name))
		}
	}
	applicationProjects := 0
	for _, project := range projects {
		name := strings.ToLower(project.Name)
		if project.RemovedAt == nil && !containsAny(name, "noderivo", "postgres", "monitor", "gateway", "proxy", "caddy") {
			applicationProjects++
		}
	}
	if applicationProjects > 0 {
		add("application", "应用节点", "medium", fmt.Sprintf("发现 %d 个业务 Compose 项目", applicationProjects))
	}
	for _, container := range containers {
		if container.RemovedAt != nil || strings.ToLower(container.State) != "running" {
			continue
		}
		identity := strings.ToLower(container.Name + " " + container.Image + " " + value(container.ComposeService))
		switch {
		case containsAny(identity, "noderivo/server", "noderivo-server"):
			add("controller", "控制器节点", "high", "Noderivo Controller 容器正在运行")
		case containsAny(identity, "caddy", "nginx", "traefik", "haproxy"):
			confidence := "medium"
			for _, port := range container.Ports {
				if port.HostPort == 80 || port.HostPort == 443 {
					confidence = "high"
				}
			}
			add("traffic-ingress", "流量入口", confidence, fmt.Sprintf("反向代理容器 %s 正在运行", container.Name))
		case containsAny(identity, "sing-box", "singbox", "wireguard", "tailscale", "hysteria", "strongswan"):
			add("network-gateway", "网络网关", "medium", fmt.Sprintf("网络组件 %s 正在运行", container.Name))
		case containsAny(identity, "prometheus", "grafana", "loki", "zabbix"):
			add("monitoring", "监控节点", "high", fmt.Sprintf("监控组件 %s 正在运行", container.Name))
		}
	}
	for _, service := range systemServices {
		name := strings.ToLower(service.Name)
		switch {
		case containsAny(name, "postgresql", "postgres"):
			add("database", "数据库节点", "high", fmt.Sprintf("systemd 服务 %s 正在运行", service.Name))
		case name == "caddy" || containsAny(name, "nginx", "traefik", "haproxy"):
			add("traffic-ingress", "流量入口", "medium", fmt.Sprintf("反向代理服务 %s 正在运行", service.Name))
		case containsAny(name, "sing-box", "singbox", "wireguard", "tailscale", "hysteria", "strongswan", "ipsec", "openvpn"):
			add("network-gateway", "网络网关", "medium", fmt.Sprintf("网络服务 %s 正在运行", service.Name))
		case name == "noderivo" || containsAny(name, "noderivo-controller"):
			add("controller", "控制器节点", "high", fmt.Sprintf("Noderivo 控制服务 %s 正在运行", service.Name))
		case containsAny(name, "prometheus", "grafana", "loki", "zabbix"):
			add("monitoring", "监控节点", "high", fmt.Sprintf("监控服务 %s 正在运行", service.Name))
		}
	}
	order := []string{"traffic-ingress", "network-gateway", "controller", "application", "database", "monitoring"}
	out := make([]inferredRole, 0, len(result))
	for _, key := range order {
		if role := result[key]; role != nil {
			out = append(out, *role)
		}
	}
	return out
}

func hostedResources(services []domain.Service, containers []domain.Container, projects []domain.ComposeProject, systemServices []domain.SystemService) []domain.HostedResource {
	out := make([]domain.HostedResource, 0)
	seen := map[string]bool{}
	add := func(category, kind, name, status, detail string) {
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, domain.HostedResource{Category: category, Kind: kind, Name: name, Status: status, Detail: detail})
	}
	for _, service := range services {
		label := service.Name
		if service.Type == "postgres" {
			label = "PostgreSQL"
		}
		category := "application"
		if service.Type == "postgres" {
			category = "data"
		}
		add(category, "service", label, service.Status, service.RuntimeType)
	}
	for _, container := range containers {
		if container.RemovedAt != nil || strings.ToLower(container.State) != "running" {
			continue
		}
		identity := strings.ToLower(container.Name + " " + container.Image)
		switch {
		case containsAny(identity, "noderivo/server", "noderivo-server"):
			add("core", "component", "Noderivo Controller", "RUNNING", container.Name)
		case containsAny(identity, "caddy"):
			add("core", "component", "Caddy", "RUNNING", container.Name)
		case containsAny(identity, "nginx"):
			add("core", "component", "Nginx", "RUNNING", container.Name)
		case containsAny(identity, "sing-box", "singbox"):
			add("network", "component", "sing-box", "RUNNING", container.Name)
		}
	}
	for _, project := range projects {
		name := strings.ToLower(project.Name)
		if project.RemovedAt == nil && !containsAny(name, "noderivo", "postgresql") {
			add("application", "compose", project.Name, project.Status, fmt.Sprintf("%d 个容器", project.ContainerCount))
		}
	}
	for _, service := range systemServices {
		name := strings.ToLower(service.Name)
		switch {
		case name == "caddy":
			add("core", "system", "Caddy", "RUNNING", "systemd")
		case containsAny(name, "sing-box", "singbox"):
			add("network", "system", "sing-box", "RUNNING", "systemd")
		case containsAny(name, "hysteria"):
			add("network", "system", "Hysteria", "RUNNING", "systemd")
		case containsAny(name, "strongswan", "ipsec"):
			add("network", "system", "strongSwan", "RUNNING", "systemd")
		case containsAny(name, "postgresql", "postgres"):
			add("data", "system", "PostgreSQL", "RUNNING", "systemd")
		case name == "noderivo" || containsAny(name, "noderivo-controller"):
			add("core", "system", "Noderivo Controller", "RUNNING", "systemd")
		}
	}
	order := map[string]int{"core": 1, "network": 2, "application": 3, "data": 4}
	sort.SliceStable(out, func(i, j int) bool { return order[out[i].Category] < order[out[j].Category] })
	return out
}

func suggestedPurpose(environment *string, labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	prefix := ""
	if environment != nil {
		prefix = map[string]string{"production": "生产环境的", "staging": "预发布环境的", "development": "开发环境的", "infrastructure": "基础设施"}[*environment]
	}
	roles := labels[0]
	if len(labels) > 1 {
		roles = strings.Join(labels[:len(labels)-1], "、") + "和" + labels[len(labels)-1]
	}
	return prefix + roles + "。"
}

func assessImpact(roles []domain.NodeRole, services []domain.Service, containers []domain.Container, projects []domain.ComposeProject, ingressRoutes []domain.IngressRoute) domain.NodeImpact {
	unknowns := []string{"尚不知道哪些应用正在连接数据库", "尚未验证外部 DNS 是否仍指向此节点"}
	if len(ingressRoutes) == 0 {
		unknowns = append([]string{"尚未发现反向代理的具体域名和上游"}, unknowns...)
	}
	impact := domain.NodeImpact{Risk: "LOW", Known: []domain.ImpactItem{}, Unknowns: unknowns}
	add := func(severity, label, evidence string) {
		impact.Known = append(impact.Known, domain.ImpactItem{Severity: severity, Label: label, Evidence: evidence})
		if severity == "CRITICAL" {
			impact.Risk = "CRITICAL"
		} else if severity == "WARNING" && impact.Risk == "LOW" {
			impact.Risk = "WARNING"
		}
	}
	for _, role := range roles {
		if role.State == "hidden" {
			continue
		}
		switch role.Key {
		case "controller":
			add("CRITICAL", "运行 Noderivo Controller", strings.Join(role.Evidence, "；"))
		case "database":
			add("CRITICAL", "运行数据库服务", strings.Join(role.Evidence, "；"))
		case "traffic-ingress":
			add("CRITICAL", "承担公网流量入口", strings.Join(role.Evidence, "；"))
		case "network-gateway":
			add("WARNING", "承担网络网关能力", strings.Join(role.Evidence, "；"))
		}
	}
	publicPorts, runningContainers := 0, 0
	for _, container := range containers {
		if container.RemovedAt != nil || strings.ToLower(container.State) != "running" {
			continue
		}
		runningContainers++
		for _, port := range container.Ports {
			if port.HostPort > 0 && (port.HostIP == "" || port.HostIP == "0.0.0.0" || port.HostIP == "::") {
				publicPorts++
			}
		}
	}
	if publicPorts > 0 {
		add("WARNING", fmt.Sprintf("存在 %d 个公网发布端口", publicPorts), "来自 Docker 端口映射")
	}
	if runningContainers > 0 {
		add("INFO", fmt.Sprintf("运行 %d 个容器", runningContainers), "来自最近一次 Docker 采集")
	}
	activeProjects := 0
	for _, project := range projects {
		if project.RemovedAt == nil {
			activeProjects++
		}
	}
	if activeProjects > 0 {
		add("INFO", fmt.Sprintf("运行 %d 个 Compose 项目", activeProjects), "停止节点会同时影响这些项目")
	}
	if len(services) > 0 {
		add("INFO", fmt.Sprintf("登记了 %d 个可连接服务", len(services)), "来自 Service Registry")
	}
	domainEvidence := map[string][]string{}
	for _, route := range ingressRoutes {
		evidence := strings.ToUpper(route.Source)
		if len(route.Upstreams) > 0 {
			evidence += " → " + strings.Join(route.Upstreams, "、")
		} else {
			evidence += " 直接提供内容"
		}
		for _, domain := range route.Domains {
			if !contains(domainEvidence[domain], evidence) {
				domainEvidence[domain] = append(domainEvidence[domain], evidence)
			}
		}
	}
	domains := make([]string, 0, len(domainEvidence))
	for domain := range domainEvidence {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	for _, domain := range domains {
		add("CRITICAL", "对外提供 "+domain, strings.Join(domainEvidence[domain], "；"))
	}
	return impact
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
func containsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}
func value(input *string) string {
	if input == nil {
		return ""
	}
	return *input
}
