-- NodeRivo v1 schema for a new PostgreSQL 17 database.
-- Functions reference tables defined later in this transaction.
SET LOCAL check_function_bodies = false;

CREATE EXTENSION IF NOT EXISTS pgcrypto WITH SCHEMA public;

CREATE FUNCTION public.bump_placement_target_generation() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF (NEW.component_id,NEW.node_id,NEW.runtime_type,NEW.runtime_ref,NEW.endpoint_type,NEW.endpoint_host,NEW.endpoint_port)
       IS DISTINCT FROM
       (OLD.component_id,OLD.node_id,OLD.runtime_type,OLD.runtime_ref,OLD.endpoint_type,OLD.endpoint_host,OLD.endpoint_port) THEN
        NEW.target_generation := OLD.target_generation + 1;
    ELSE
        NEW.target_generation := OLD.target_generation;
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_agent_upgrade_audit_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE node_workspace uuid;
BEGIN
    IF TG_OP='UPDATE' THEN
        IF (NEW.node_id,NEW.workspace_id) IS DISTINCT FROM (OLD.node_id,OLD.workspace_id) THEN
            RAISE EXCEPTION 'Agent upgrade Audit identity is immutable';
        END IF;
        RETURN NEW;
    END IF;
    SELECT workspace_id INTO node_workspace FROM nodes WHERE id=NEW.node_id;
    IF node_workspace IS NULL OR (NEW.workspace_id IS NOT NULL AND NEW.workspace_id<>node_workspace) THEN
        RAISE EXCEPTION 'Agent upgrade Audit Node/Workspace conflict';
    END IF;
    NEW.workspace_id := node_workspace;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_business_link_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE business_workspace uuid; resource_workspace uuid;
BEGIN
    SELECT workspace_id INTO business_workspace FROM businesses WHERE id=NEW.business_id;
    SELECT workspace_id INTO resource_workspace FROM components WHERE id=NEW.component_id;
    IF business_workspace IS NULL OR business_workspace IS DISTINCT FROM resource_workspace THEN
        RAISE EXCEPTION 'Business Resource link Workspace conflict';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_business_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.workspace_id IS NULL THEN RAISE EXCEPTION 'Business requires Workspace'; END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_candidate_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE node_workspace uuid; component_workspace uuid;
BEGIN
    SELECT workspace_id INTO node_workspace FROM nodes WHERE id=NEW.node_id;
    IF node_workspace IS NULL THEN RAISE EXCEPTION 'Candidate Node is inaccessible'; END IF;
    NEW.workspace_id := COALESCE(NEW.workspace_id,node_workspace);
    IF NEW.workspace_id<>node_workspace THEN RAISE EXCEPTION 'Candidate and Node Workspace differ'; END IF;
    IF NEW.classified_component_id IS NOT NULL THEN
        SELECT workspace_id INTO component_workspace FROM components WHERE id=NEW.classified_component_id;
        IF component_workspace IS NULL OR component_workspace<>NEW.workspace_id THEN RAISE EXCEPTION 'Candidate and Component Workspace differ'; END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_capability_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE resource_workspace uuid; target_workspace uuid;
BEGIN
    SELECT workspace_id INTO resource_workspace FROM components WHERE id=NEW.component_id;
    IF NEW.status='UNAVAILABLE' AND resource_workspace IS NOT NULL THEN RETURN NEW; END IF;
    SELECT c.workspace_id INTO target_workspace FROM component_placements p
        JOIN components c ON c.id=p.component_id WHERE p.legacy_service_id=NEW.legacy_service_id
        AND p.component_id=NEW.component_id;
    IF resource_workspace IS NULL OR resource_workspace IS DISTINCT FROM target_workspace THEN
        RAISE EXCEPTION 'Capability Placement Workspace conflict';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_component_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.workspace_id IS NULL THEN RAISE EXCEPTION 'Resource requires Workspace'; END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_node_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.workspace_id IS NULL THEN RAISE EXCEPTION 'Node requires Workspace'; END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_placement_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE resource_workspace uuid; node_workspace uuid;
BEGIN
    SELECT workspace_id INTO resource_workspace FROM components WHERE id=NEW.component_id;
    SELECT workspace_id INTO node_workspace FROM nodes WHERE id=NEW.node_id;
    IF resource_workspace IS NULL OR resource_workspace IS DISTINCT FROM node_workspace THEN
        RAISE EXCEPTION 'Placement Workspace conflict';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_resource_http_profile() RETURNS trigger
    LANGUAGE plpgsql
    AS $_$
BEGIN
    IF TG_OP='UPDATE' AND NEW.service_id IS NULL AND OLD.service_id IS NOT NULL THEN
        NEW.enabled := false;
        NEW.revision := OLD.revision+1;
        NEW.updated_at := now();
    END IF;
    IF NEW.service_id IS NOT NULL THEN
        SELECT p.id INTO NEW.placement_id FROM component_placements p
        WHERE p.legacy_service_id=NEW.service_id AND p.component_id=NEW.resource_id;
    ELSE
        NEW.placement_id := NULL;
    END IF;
    IF NEW.enabled AND NOT EXISTS (SELECT 1 FROM workspaces w JOIN users u ON u.id=w.owner_user_id
        WHERE w.id=NEW.workspace_id AND u.id=NEW.confirmed_by_user_id AND u.status='active') THEN
        RAISE EXCEPTION 'HTTP Profile owner is inaccessible';
    END IF;
    IF NEW.enabled AND NOT EXISTS (
        SELECT 1 FROM components c
        JOIN component_capabilities cc ON cc.component_id=c.id AND cc.type='tcp' AND cc.status<>'UNAVAILABLE'
        JOIN component_placements p ON p.id=NEW.placement_id AND p.component_id=c.id
            AND p.legacy_service_id=NEW.service_id
        JOIN nodes n ON n.id=p.node_id AND n.workspace_id=c.workspace_id
        WHERE c.id=NEW.resource_id AND c.workspace_id=NEW.workspace_id
          AND c.managed_at IS NOT NULL AND c.archived_at IS NULL
          AND p.target_type='tcp' AND p.source='discovery' AND p.status IN ('RUNNING','UNKNOWN')
          AND (p.runtime_type='docker' OR (p.runtime_type='systemd' AND p.runtime_ref ~ '^socket:[0-9]+$'
              AND p.endpoint_type='host' AND p.endpoint_host IN ('127.0.0.1','::1')))
          AND p.endpoint_type=NEW.confirmed_endpoint_type AND p.endpoint_port=NEW.confirmed_port
          AND (p.endpoint_type<>'host' OR p.endpoint_host=NEW.confirmed_host)
    ) THEN
        RAISE EXCEPTION 'HTTP Profile target is not a managed TCP Resource Placement';
    END IF;
    IF TG_OP='UPDATE' AND (NEW.resource_id IS DISTINCT FROM OLD.resource_id
       OR NEW.workspace_id IS DISTINCT FROM OLD.workspace_id OR NEW.revision <= OLD.revision) THEN
        RAISE EXCEPTION 'HTTP Profile identity/revision conflict';
    END IF;
    RETURN NEW;
END $_$;

CREATE FUNCTION public.check_tunnel_audit_workspace() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE target_workspace uuid; node_workspace uuid; token_user uuid; member_allowed boolean;
BEGIN
    IF TG_OP='UPDATE' THEN
        IF (NEW.service_id,NEW.placement_id,NEW.node_id,NEW.user_id,NEW.workspace_id,NEW.cli_token_id)
           IS DISTINCT FROM
           (OLD.service_id,OLD.placement_id,OLD.node_id,OLD.user_id,OLD.workspace_id,OLD.cli_token_id) THEN
            RAISE EXCEPTION 'Tunnel Audit identity is immutable';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.placement_id IS NULL THEN
        SELECT p.id INTO NEW.placement_id FROM component_placements p
        WHERE p.legacy_service_id=NEW.service_id AND p.node_id=NEW.node_id;
    END IF;
    SELECT c.workspace_id INTO target_workspace FROM component_placements p
        JOIN components c ON c.id=p.component_id WHERE p.id=NEW.placement_id
          AND p.legacy_service_id=NEW.service_id AND p.node_id=NEW.node_id;
    SELECT workspace_id INTO node_workspace FROM nodes WHERE id=NEW.node_id;
    SELECT EXISTS(SELECT 1 FROM users u JOIN workspaces w ON w.id=NEW.workspace_id
        WHERE u.id=NEW.user_id AND u.status='active' AND (w.owner_user_id=u.id OR EXISTS
            (SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=w.id AND m.user_id=u.id))) INTO member_allowed;
    IF NEW.cli_token_id IS NOT NULL THEN SELECT user_id INTO token_user FROM cli_tokens WHERE id=NEW.cli_token_id; END IF;
    IF NEW.workspace_id IS NULL OR NEW.workspace_id IS DISTINCT FROM target_workspace
       OR NEW.workspace_id IS DISTINCT FROM node_workspace OR NOT member_allowed
       OR (NEW.cli_token_id IS NOT NULL AND NEW.user_id IS DISTINCT FROM token_user) THEN
        RAISE EXCEPTION 'Tunnel Audit Workspace conflict';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.check_web_access_audit() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP='UPDATE' THEN
        IF (NEW.user_id,NEW.workspace_id,NEW.resource_id,NEW.resource_name,NEW.resource_slug,
            NEW.service_id,NEW.placement_id,NEW.node_id,NEW.profile_revision) IS DISTINCT FROM
           (OLD.user_id,OLD.workspace_id,OLD.resource_id,OLD.resource_name,OLD.resource_slug,
            OLD.service_id,OLD.placement_id,OLD.node_id,OLD.profile_revision) THEN
            RAISE EXCEPTION 'Web Access Audit identity is immutable';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.placement_id IS NULL THEN
        SELECT p.id INTO NEW.placement_id FROM component_placements p
        WHERE p.legacy_service_id=NEW.service_id AND p.component_id=NEW.resource_id;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM resource_http_profiles p
        JOIN users u ON u.id=NEW.user_id AND u.status='active'
        WHERE p.resource_id=NEW.resource_id AND p.placement_id=NEW.placement_id
          AND p.service_id=NEW.service_id AND p.workspace_id=NEW.workspace_id
          AND p.revision=NEW.profile_revision AND p.enabled
          AND (EXISTS (SELECT 1 FROM workspaces w WHERE w.id=p.workspace_id AND w.owner_user_id=u.id)
            OR EXISTS (SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=p.workspace_id AND m.user_id=u.id))) THEN
        RAISE EXCEPTION 'Web Access Audit member/profile conflict';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.invalidate_account_links() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF lower(OLD.email) IS DISTINCT FROM lower(NEW.email) THEN
        NEW.email_verified_at := NULL;
    END IF;
    IF OLD.password_hash IS DISTINCT FROM NEW.password_hash OR OLD.status IS DISTINCT FROM NEW.status
       OR lower(OLD.email) IS DISTINCT FROM lower(NEW.email) THEN
        DELETE FROM public_account_links WHERE user_id=OLD.id OR email=lower(NEW.email) OR email=lower(OLD.email);
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION public.mark_workspace_in_use() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE workspaces SET never_used=false WHERE id=NEW.workspace_id AND never_used;
    RETURN NEW;
END $$;

CREATE FUNCTION public.mark_workspace_settings_in_use() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.never_used := false;
    RETURN NEW;
END $$;

CREATE FUNCTION public.noderivo_scope_allows(w uuid) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT current_setting('noderivo.system',true)='true'
        OR (w IS NOT NULL AND w::text=current_setting('noderivo.workspace_id',true))
$$;

CREATE FUNCTION public.noderivo_user_workspace(account_id uuid, preferred uuid) RETURNS TABLE(id uuid, owner_user_id uuid)
    LANGUAGE sql STABLE
    AS $$
    SELECT w.id,w.owner_user_id FROM workspaces w JOIN users u ON u.id=account_id
    WHERE w.owner_user_id=u.id OR EXISTS (
        SELECT 1 FROM workspace_memberships m WHERE m.workspace_id=w.id AND m.user_id=u.id
    )
    ORDER BY (w.id=preferred) DESC NULLS LAST, (w.id=u.last_workspace_id) DESC NULLS LAST,
             (w.owner_user_id=u.id) DESC,w.created_at,w.id
    LIMIT 1
$$;

CREATE FUNCTION public.on_resource_placement_change() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP='DELETE' THEN
        PERFORM refresh_resource_placement_state(OLD.component_id);
        RETURN OLD;
    END IF;
    IF TG_OP='UPDATE' THEN
        IF OLD.component_id IS DISTINCT FROM NEW.component_id THEN
            PERFORM refresh_resource_placement_state(OLD.component_id);
        END IF;
    END IF;
    PERFORM refresh_resource_placement_state(NEW.component_id);
    RETURN NEW;
END $$;

CREATE FUNCTION public.refresh_resource_placement_state(resource_id uuid) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE component_capabilities cc SET
        status=CASE WHEN EXISTS (
            SELECT 1 FROM component_placements p WHERE p.component_id=resource_id
              AND p.target_type=cc.type AND p.status IN ('RUNNING','UNKNOWN')
        ) THEN 'AVAILABLE' ELSE 'UNAVAILABLE' END,
        updated_at=now()
    WHERE cc.component_id=resource_id;
    UPDATE components c SET
        status=CASE
            WHEN EXISTS (SELECT 1 FROM component_placements p WHERE p.component_id=c.id AND p.status='RUNNING') THEN 'RUNNING'
            WHEN EXISTS (SELECT 1 FROM component_placements p WHERE p.component_id=c.id AND p.status='DEGRADED') THEN 'DEGRADED'
            WHEN EXISTS (SELECT 1 FROM component_placements p WHERE p.component_id=c.id AND p.status='UNKNOWN') THEN 'UNKNOWN'
            ELSE 'STOPPED' END,
        updated_at=now()
    WHERE c.id=resource_id;
END $$;

CREATE FUNCTION public.retire_deleted_placement_access() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE resource_http_profiles SET enabled=false,revision=revision+1,updated_at=now()
    WHERE placement_id=OLD.id AND enabled;
    RETURN OLD;
END $$;

CREATE TABLE public.access_security_audits (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    workspace_id uuid,
    resource_id uuid,
    event_type text NOT NULL,
    result text NOT NULL,
    reason text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT access_security_audits_event_type_check CHECK ((event_type = ANY (ARRAY['passkey_registered'::text, 'passkey_registration_denied'::text, 'passkey_revoked'::text, 'step_up_success'::text, 'step_up_denied'::text, 'policy_changed'::text, 'grant_issued'::text, 'grant_denied'::text, 'grant_revoked'::text, 'recovery_started'::text, 'recovery_completed'::text]))),
    CONSTRAINT access_security_audits_result_check CHECK ((result = ANY (ARRAY['allowed'::text, 'denied'::text])))
);

CREATE TABLE public.admin_sessions (
    session_hash text NOT NULL,
    csrf_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    user_id uuid NOT NULL,
    active_workspace_id uuid,
    authenticated_at timestamp with time zone DEFAULT now() NOT NULL,
    step_up_at timestamp with time zone,
    step_up_factor text,
    CONSTRAINT admin_sessions_step_up_factor_check CHECK (((step_up_factor IS NULL) OR (step_up_factor = 'webauthn_uv'::text)))
);

CREATE TABLE public.agent_upgrade_audits (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    node_id uuid NOT NULL,
    from_version text,
    target_version text NOT NULL,
    status text NOT NULL,
    error_code text,
    requested_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    completed_at timestamp with time zone,
    workspace_id uuid NOT NULL,
    CONSTRAINT agent_upgrade_audits_status_check CHECK ((status = ANY (ARRAY['REQUESTED'::text, 'ACCEPTED'::text, 'DOWNLOADING'::text, 'INSTALLING'::text, 'SUCCEEDED'::text, 'FAILED'::text])))
);

ALTER TABLE ONLY public.agent_upgrade_audits FORCE ROW LEVEL SECURITY;

CREATE TABLE public.business_component_links (
    business_id uuid NOT NULL,
    component_id uuid NOT NULL,
    relation_type text DEFAULT 'shared'::text NOT NULL,
    is_primary boolean DEFAULT false NOT NULL,
    note text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT business_component_links_note_check CHECK (((note IS NULL) OR (length(note) <= 500))),
    CONSTRAINT business_component_links_relation_type_check CHECK ((relation_type = ANY (ARRAY['owner'::text, 'shared'::text, 'dependency'::text])))
);

ALTER TABLE ONLY public.business_component_links FORCE ROW LEVEL SECURITY;

CREATE TABLE public.business_grouping_rules (
    entry_key text NOT NULL,
    business_id text NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    workspace_id uuid DEFAULT (NULLIF(current_setting('noderivo.workspace_id'::text, true), ''::text))::uuid NOT NULL
);

ALTER TABLE ONLY public.business_grouping_rules FORCE ROW LEVEL SECURITY;

CREATE TABLE public.businesses (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    description text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    workspace_id uuid DEFAULT (NULLIF(current_setting('noderivo.workspace_id'::text, true), ''::text))::uuid NOT NULL,
    CONSTRAINT businesses_description_check CHECK (((description IS NULL) OR (length(description) <= 500))),
    CONSTRAINT businesses_name_check CHECK (((length(name) >= 1) AND (length(name) <= 100))),
    CONSTRAINT businesses_slug_check CHECK ((slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'::text))
);

ALTER TABLE ONLY public.businesses FORCE ROW LEVEL SECURITY;

CREATE TABLE public.cli_access_grant_nonces (
    grant_id uuid NOT NULL,
    nonce text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT cli_access_grant_nonces_nonce_check CHECK (((length(nonce) >= 16) AND (length(nonce) <= 128)))
);

CREATE TABLE public.cli_access_grants (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    cli_token_id uuid NOT NULL,
    user_id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    resource_id uuid NOT NULL,
    service_id uuid NOT NULL,
    policy_revision bigint NOT NULL,
    policy_level text NOT NULL,
    device_public_key bytea NOT NULL,
    secret_hash text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    approved_at timestamp with time zone,
    console_session_hash text,
    revoked_at timestamp with time zone,
    placement_id uuid,
    node_id uuid,
    target_generation bigint,
    CONSTRAINT cli_access_grants_device_public_key_check CHECK ((octet_length(device_public_key) = 32)),
    CONSTRAINT cli_access_grants_policy_level_check CHECK ((policy_level = ANY (ARRAY['protected'::text, 'sensitive'::text]))),
    CONSTRAINT cli_access_grants_secret_hash_check CHECK ((length(secret_hash) = 64)),
    CONSTRAINT cli_access_grants_target_generation_check CHECK ((target_generation > 0))
);

ALTER TABLE ONLY public.cli_access_grants FORCE ROW LEVEL SECURITY;

CREATE TABLE public.cli_tokens (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    name text NOT NULL,
    token_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    user_id uuid NOT NULL,
    CONSTRAINT cli_tokens_name_check CHECK (((length(name) >= 1) AND (length(name) <= 100)))
);

CREATE TABLE public.component_capabilities (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    component_id uuid NOT NULL,
    type text NOT NULL,
    status text DEFAULT 'AVAILABLE'::text NOT NULL,
    legacy_service_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT component_capabilities_status_check CHECK ((status = ANY (ARRAY['AVAILABLE'::text, 'UNAVAILABLE'::text, 'UNKNOWN'::text]))),
    CONSTRAINT component_capabilities_type_check CHECK ((type = ANY (ARRAY['ssh'::text, 'postgres'::text, 'tcp'::text])))
);

ALTER TABLE ONLY public.component_capabilities FORCE ROW LEVEL SECURITY;

CREATE TABLE public.component_placements (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    component_id uuid NOT NULL,
    node_id uuid NOT NULL,
    runtime_type text NOT NULL,
    runtime_ref text,
    endpoint_type text NOT NULL,
    endpoint_host text NOT NULL,
    endpoint_port integer NOT NULL,
    status text DEFAULT 'UNKNOWN'::text NOT NULL,
    source text NOT NULL,
    legacy_service_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    target_generation bigint DEFAULT 1 NOT NULL,
    target_type text,
    target_version text,
    discovery_key text,
    internal_host text,
    internal_port integer,
    CONSTRAINT component_placements_endpoint_host_check CHECK (((length(endpoint_host) >= 1) AND (length(endpoint_host) <= 255))),
    CONSTRAINT component_placements_endpoint_port_check CHECK (((endpoint_port >= 1) AND (endpoint_port <= 65535))),
    CONSTRAINT component_placements_endpoint_type_check CHECK ((endpoint_type = ANY (ARRAY['host'::text, 'docker'::text]))),
    CONSTRAINT component_placements_internal_host_check CHECK (((internal_host IS NULL) OR (length(internal_host) <= 255))),
    CONSTRAINT component_placements_internal_port_check CHECK (((internal_port IS NULL) OR ((internal_port >= 1) AND (internal_port <= 65535)))),
    CONSTRAINT component_placements_runtime_type_check CHECK ((runtime_type = ANY (ARRAY['systemd'::text, 'docker'::text]))),
    CONSTRAINT component_placements_source_check CHECK ((source = ANY (ARRAY['manual'::text, 'discovery'::text, 'builtin'::text, 'migration'::text]))),
    CONSTRAINT component_placements_status_check CHECK ((status = ANY (ARRAY['UNKNOWN'::text, 'RUNNING'::text, 'STOPPED'::text, 'DEGRADED'::text]))),
    CONSTRAINT component_placements_target_generation_check CHECK ((target_generation > 0)),
    CONSTRAINT component_placements_target_version_check CHECK (((target_version IS NULL) OR (length(target_version) <= 100)))
);

ALTER TABLE ONLY public.component_placements FORCE ROW LEVEL SECURITY;

CREATE TABLE public.components (
    id uuid NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    status text DEFAULT 'UNKNOWN'::text NOT NULL,
    source text NOT NULL,
    legacy_service_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    managed_at timestamp with time zone,
    archived_at timestamp with time zone,
    workspace_id uuid NOT NULL,
    favorite boolean DEFAULT false NOT NULL,
    hidden boolean DEFAULT false NOT NULL,
    auto_discovered boolean DEFAULT false NOT NULL,
    user_renamed boolean DEFAULT false NOT NULL,
    discovery_state text DEFAULT 'CURRENT'::text NOT NULL,
    last_discovered_at timestamp with time zone,
    container_name text,
    container_image text,
    container_network_mode text,
    compose_project text,
    compose_service text,
    tcp_port integer,
    service_hint text,
    endpoint_source text,
    endpoint_declared boolean DEFAULT false NOT NULL,
    endpoint_listening boolean DEFAULT false NOT NULL,
    listen_address text,
    web_protocol text,
    access_policy text DEFAULT 'standard'::text NOT NULL,
    access_policy_revision bigint DEFAULT 1 NOT NULL,
    display_label text DEFAULT ''::text NOT NULL,
    CONSTRAINT components_access_policy_check CHECK ((access_policy = ANY (ARRAY['standard'::text, 'protected'::text, 'sensitive'::text]))),
    CONSTRAINT components_access_policy_revision_check CHECK ((access_policy_revision > 0)),
    CONSTRAINT components_discovery_state_check CHECK ((discovery_state = ANY (ARRAY['CURRENT'::text, 'MISSING'::text]))),
    CONSTRAINT components_display_label_check CHECK ((char_length(display_label) <= 100)),
    CONSTRAINT components_endpoint_source_check CHECK (((endpoint_source IS NULL) OR (endpoint_source = ANY (ARRAY['declared'::text, 'listening'::text, 'inferred'::text])))),
    CONSTRAINT components_kind_check CHECK (((length(kind) >= 1) AND (length(kind) <= 50))),
    CONSTRAINT components_name_check CHECK (((length(name) >= 1) AND (length(name) <= 100))),
    CONSTRAINT components_slug_check CHECK ((slug ~ '^[a-z0-9][a-z0-9-]{0,62}$'::text)),
    CONSTRAINT components_source_check CHECK ((source = ANY (ARRAY['manual'::text, 'discovery'::text, 'builtin'::text, 'migration'::text]))),
    CONSTRAINT components_status_check CHECK ((status = ANY (ARRAY['UNKNOWN'::text, 'RUNNING'::text, 'STOPPED'::text, 'DEGRADED'::text]))),
    CONSTRAINT components_tcp_port_check CHECK (((tcp_port IS NULL) OR ((tcp_port >= 1) AND (tcp_port <= 65535)))),
    CONSTRAINT components_web_protocol_check CHECK (((web_protocol IS NULL) OR (web_protocol = 'http/1.1'::text)))
);

ALTER TABLE ONLY public.components FORCE ROW LEVEL SECURITY;

CREATE TABLE public.compose_projects (
    workload_id uuid NOT NULL,
    name text NOT NULL,
    working_directory text
);

ALTER TABLE ONLY public.compose_projects FORCE ROW LEVEL SECURITY;

CREATE TABLE public.containers (
    workload_id uuid NOT NULL,
    container_id text NOT NULL,
    image text NOT NULL,
    state text NOT NULL,
    status text NOT NULL,
    health_status text,
    container_created_at timestamp with time zone,
    started_at timestamp with time zone,
    finished_at timestamp with time zone,
    restart_count integer DEFAULT 0 NOT NULL,
    exit_code integer,
    ports jsonb DEFAULT '[]'::jsonb NOT NULL,
    compose_project_id uuid,
    compose_service text,
    compose_oneoff boolean DEFAULT false NOT NULL,
    details_collected_at timestamp with time zone,
    swarm_service_id text,
    swarm_task_id text,
    restart_policy text
);

ALTER TABLE ONLY public.containers FORCE ROW LEVEL SECURITY;

CREATE TABLE public.node_ingress_routes (
    node_id uuid NOT NULL,
    source text NOT NULL,
    route_key text NOT NULL,
    domains jsonb DEFAULT '[]'::jsonb NOT NULL,
    listeners jsonb DEFAULT '[]'::jsonb NOT NULL,
    upstreams jsonb DEFAULT '[]'::jsonb NOT NULL,
    redirects jsonb DEFAULT '[]'::jsonb NOT NULL,
    first_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    removed_at timestamp with time zone,
    source_instance text DEFAULT 'host'::text NOT NULL,
    route_id text DEFAULT ''::text NOT NULL,
    hostname text DEFAULT ''::text NOT NULL,
    entrypoint text DEFAULT ''::text NOT NULL,
    tls_enabled boolean DEFAULT false NOT NULL,
    tls_status text DEFAULT 'unknown'::text NOT NULL,
    tls_error_code text DEFAULT ''::text NOT NULL,
    tls_checked_at timestamp with time zone,
    tls_expires_at timestamp with time zone,
    tls_days_remaining integer,
    tls_connect_address text DEFAULT ''::text NOT NULL,
    tls_network_view text DEFAULT ''::text NOT NULL
);

ALTER TABLE ONLY public.node_ingress_routes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.node_ingress_sources (
    node_id uuid NOT NULL,
    source text NOT NULL,
    instance text NOT NULL,
    status text NOT NULL,
    error_code text DEFAULT ''::text NOT NULL,
    last_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    last_complete_at timestamp with time zone,
    removed_at timestamp with time zone,
    CONSTRAINT node_ingress_sources_status_check CHECK ((status = ANY (ARRAY['complete'::text, 'partial'::text, 'failed'::text, 'unsupported'::text])))
);

ALTER TABLE ONLY public.node_ingress_sources FORCE ROW LEVEL SECURITY;

CREATE TABLE public.node_metrics (
    node_id uuid NOT NULL,
    cpu_usage_percent double precision,
    memory_total bigint,
    memory_available bigint,
    memory_used bigint,
    memory_usage_percent double precision,
    disks jsonb DEFAULT '[]'::jsonb NOT NULL,
    load_1 double precision,
    load_5 double precision,
    load_15 double precision,
    uptime_seconds bigint,
    sampled_at timestamp with time zone NOT NULL,
    received_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT node_metrics_cpu_usage_percent_check CHECK (((cpu_usage_percent >= (0)::double precision) AND (cpu_usage_percent <= (100)::double precision))),
    CONSTRAINT node_metrics_memory_usage_percent_check CHECK (((memory_usage_percent >= (0)::double precision) AND (memory_usage_percent <= (100)::double precision)))
);

ALTER TABLE ONLY public.node_metrics FORCE ROW LEVEL SECURITY;

CREATE TABLE public.node_report_state (
    node_id uuid NOT NULL,
    last_report_id text NOT NULL,
    last_sampled_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.node_report_state FORCE ROW LEVEL SECURITY;

CREATE TABLE public.node_system_services (
    node_id uuid NOT NULL,
    name text NOT NULL,
    state text NOT NULL,
    first_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    removed_at timestamp with time zone,
    CONSTRAINT node_system_services_name_check CHECK (((length(name) >= 1) AND (length(name) <= 255))),
    CONSTRAINT node_system_services_state_check CHECK (((length(state) >= 1) AND (length(state) <= 50)))
);

ALTER TABLE ONLY public.node_system_services FORCE ROW LEVEL SECURITY;

CREATE TABLE public.node_tokens (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    node_id uuid NOT NULL,
    token_hash text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone
);

ALTER TABLE ONLY public.node_tokens FORCE ROW LEVEL SECURITY;

CREATE TABLE public.nodes (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    name text NOT NULL,
    ip_address inet,
    provider text,
    region text,
    hostname text,
    os text,
    architecture text,
    cpu_cores integer,
    memory_total bigint,
    last_seen_at timestamp with time zone,
    system_last_success_at timestamp with time zone,
    metrics_last_success_at timestamp with time zone,
    docker_last_success_at timestamp with time zone,
    system_error_code text,
    metrics_error_code text,
    docker_error_code text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    docker_last_attempt_at timestamp with time zone,
    ssh_host_alias text,
    agent_version text,
    desired_agent_version text,
    agent_upgrade_status text,
    agent_upgrade_error text,
    agent_upgrade_requested_at timestamp with time zone,
    agent_upgrade_completed_at timestamp with time zone,
    environment text,
    purpose text,
    owner_name text,
    criticality text DEFAULT 'NORMAL'::text NOT NULL,
    protection_mode text DEFAULT 'AUTO'::text NOT NULL,
    manual_roles text[] DEFAULT '{}'::text[] NOT NULL,
    role_overrides jsonb DEFAULT '{}'::jsonb NOT NULL,
    machine_id text,
    os_version text,
    network_interfaces jsonb,
    primary_local_address inet,
    network_observed_at timestamp with time zone,
    network_changed_at timestamp with time zone,
    primary_local_changed_at timestamp with time zone,
    observed_source_address inet,
    source_observed_at timestamp with time zone,
    source_changed_at timestamp with time zone,
    workspace_id uuid DEFAULT (NULLIF(current_setting('noderivo.workspace_id'::text, true), ''::text))::uuid NOT NULL,
    gateway_capable boolean DEFAULT false NOT NULL,
    gateway_origin text DEFAULT ''::text NOT NULL,
    CONSTRAINT nodes_agent_upgrade_status_check CHECK (((agent_upgrade_status IS NULL) OR (agent_upgrade_status = ANY (ARRAY['REQUESTED'::text, 'ACCEPTED'::text, 'DOWNLOADING'::text, 'INSTALLING'::text, 'SUCCEEDED'::text, 'FAILED'::text])))),
    CONSTRAINT nodes_cpu_cores_check CHECK (((cpu_cores IS NULL) OR (cpu_cores > 0))),
    CONSTRAINT nodes_criticality_check CHECK ((criticality = ANY (ARRAY['NORMAL'::text, 'IMPORTANT'::text, 'CRITICAL'::text]))),
    CONSTRAINT nodes_environment_check CHECK (((environment IS NULL) OR (environment = ANY (ARRAY['production'::text, 'staging'::text, 'development'::text, 'infrastructure'::text])))),
    CONSTRAINT nodes_machine_id_check CHECK (((machine_id IS NULL) OR ((length(machine_id) >= 1) AND (length(machine_id) <= 128)))),
    CONSTRAINT nodes_memory_total_check CHECK (((memory_total IS NULL) OR (memory_total >= 0))),
    CONSTRAINT nodes_name_check CHECK (((length(name) >= 1) AND (length(name) <= 100))),
    CONSTRAINT nodes_os_version_check CHECK (((os_version IS NULL) OR (length(os_version) <= 200))),
    CONSTRAINT nodes_owner_name_check CHECK (((owner_name IS NULL) OR (length(owner_name) <= 100))),
    CONSTRAINT nodes_protection_mode_check CHECK ((protection_mode = ANY (ARRAY['AUTO'::text, 'PROTECTED'::text, 'UNPROTECTED'::text]))),
    CONSTRAINT nodes_provider_check CHECK (((provider IS NULL) OR (length(provider) <= 100))),
    CONSTRAINT nodes_purpose_check CHECK (((purpose IS NULL) OR (length(purpose) <= 500))),
    CONSTRAINT nodes_region_check CHECK (((region IS NULL) OR (length(region) <= 100))),
    CONSTRAINT nodes_ssh_host_alias_check CHECK (((ssh_host_alias IS NULL) OR ((length(ssh_host_alias) >= 1) AND (length(ssh_host_alias) <= 255))))
);

ALTER TABLE ONLY public.nodes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.official_gateway_hours (
    workspace_id uuid NOT NULL,
    window_start timestamp with time zone NOT NULL,
    starts integer NOT NULL
);

ALTER TABLE ONLY public.official_gateway_hours FORCE ROW LEVEL SECURITY;

CREATE TABLE public.passkey_challenges (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    session_hash text NOT NULL,
    purpose text NOT NULL,
    ceremony jsonb NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    consumed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT passkey_challenges_purpose_check CHECK ((purpose = ANY (ARRAY['register'::text, 'step_up'::text])))
);

CREATE TABLE public.passkey_credentials (
    credential_id bytea NOT NULL,
    user_id uuid NOT NULL,
    name text NOT NULL,
    credential jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    CONSTRAINT passkey_credentials_name_check CHECK (((length(name) >= 1) AND (length(name) <= 100)))
);

CREATE TABLE public.passkey_recovery_codes (
    user_id uuid NOT NULL,
    code_hash bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    consumed_at timestamp with time zone
);

CREATE TABLE public.platform_mail_audit (
    revision bigint NOT NULL,
    actor_id uuid NOT NULL,
    action text NOT NULL,
    occurred_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE public.platform_mail_settings (
    singleton boolean DEFAULT true NOT NULL,
    revision bigint DEFAULT 0 NOT NULL,
    settings jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT platform_mail_settings_singleton_check CHECK (singleton)
);

CREATE TABLE public.problems (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    problem_key text NOT NULL,
    type text NOT NULL,
    severity text NOT NULL,
    node_id uuid NOT NULL,
    workload_id uuid,
    resource_key text,
    message text NOT NULL,
    detected_at timestamp with time zone NOT NULL,
    last_observed_at timestamp with time zone NOT NULL,
    resolved_at timestamp with time zone,
    acknowledged_at timestamp with time zone,
    acknowledged_by uuid,
    CONSTRAINT problems_severity_check CHECK ((severity = ANY (ARRAY['INFO'::text, 'WARNING'::text, 'CRITICAL'::text])))
);

ALTER TABLE ONLY public.problems FORCE ROW LEVEL SECURITY;

CREATE TABLE public.public_account_links (
    token_hash text NOT NULL,
    purpose text NOT NULL,
    email text NOT NULL,
    user_id uuid,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT public_account_links_purpose_check CHECK ((purpose = ANY (ARRAY['signup'::text, 'reset'::text, 'bind'::text])))
);

CREATE TABLE public.public_mail_limits (
    scope_hash text NOT NULL,
    window_start timestamp with time zone NOT NULL,
    attempts integer NOT NULL
);

CREATE TABLE public.resource_http_profiles (
    resource_id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    service_id uuid,
    scheme text DEFAULT 'http'::text NOT NULL,
    confirmed_endpoint_type text NOT NULL,
    confirmed_host text,
    confirmed_port integer NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    confirmed_by_user_id uuid NOT NULL,
    confirmed_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    placement_id uuid,
    CONSTRAINT resource_http_profiles_check CHECK ((((confirmed_endpoint_type = 'host'::text) AND (confirmed_host IS NOT NULL)) OR ((confirmed_endpoint_type = 'docker'::text) AND (confirmed_host IS NULL)))),
    CONSTRAINT resource_http_profiles_confirmed_endpoint_type_check CHECK ((confirmed_endpoint_type = ANY (ARRAY['host'::text, 'docker'::text]))),
    CONSTRAINT resource_http_profiles_confirmed_port_check CHECK (((confirmed_port >= 1) AND (confirmed_port <= 65535))),
    CONSTRAINT resource_http_profiles_revision_check CHECK ((revision > 0)),
    CONSTRAINT resource_http_profiles_scheme_check CHECK ((scheme = 'http'::text))
);

ALTER TABLE ONLY public.resource_http_profiles FORCE ROW LEVEL SECURITY;

CREATE TABLE public.resource_identity_transitions (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    workspace_id uuid NOT NULL,
    old_resource_id uuid NOT NULL,
    new_resource_id uuid NOT NULL,
    placement_id uuid NOT NULL,
    node_id uuid NOT NULL,
    reason text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.resource_identity_transitions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.service_candidates (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    node_id uuid NOT NULL,
    discovery_key text NOT NULL,
    suggested_name text NOT NULL,
    type text NOT NULL,
    runtime_type text NOT NULL,
    runtime_ref text,
    endpoint_type text NOT NULL,
    endpoint_host text NOT NULL,
    endpoint_port integer NOT NULL,
    internal_host text,
    internal_port integer,
    status text DEFAULT 'UNKNOWN'::text NOT NULL,
    state text DEFAULT 'PENDING'::text NOT NULL,
    first_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    classified_component_id uuid,
    classified_at timestamp with time zone,
    ignored_at timestamp with time zone,
    workspace_id uuid NOT NULL,
    CONSTRAINT service_candidates_endpoint_port_check CHECK (((endpoint_port >= 1) AND (endpoint_port <= 65535))),
    CONSTRAINT service_candidates_state_check CHECK ((state = ANY (ARRAY['PENDING'::text, 'CLASSIFIED'::text, 'IGNORED'::text])))
);

ALTER TABLE ONLY public.service_candidates FORCE ROW LEVEL SECURITY;

CREATE TABLE public.swarm_services (
    node_id uuid NOT NULL,
    service_id text NOT NULL,
    name text NOT NULL,
    desired integer NOT NULL,
    running integer NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    removed_at timestamp with time zone
);

ALTER TABLE ONLY public.swarm_services FORCE ROW LEVEL SECURITY;

CREATE TABLE public.tunnel_audits (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    service_id uuid NOT NULL,
    node_id uuid NOT NULL,
    cli_token_id uuid,
    transport_type text NOT NULL,
    local_host text NOT NULL,
    local_port integer NOT NULL,
    target_host text NOT NULL,
    target_port integer NOT NULL,
    client_version text,
    status text NOT NULL,
    error_code text,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    user_name text NOT NULL,
    result text,
    active_at timestamp with time zone,
    ended_at timestamp with time zone,
    tunnel_session_id text,
    bytes_up bigint DEFAULT 0 NOT NULL,
    bytes_down bigint DEFAULT 0 NOT NULL,
    close_reason text,
    resource_id uuid,
    resource_name text,
    resource_slug text,
    resource_action text,
    user_id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    placement_id uuid,
    CONSTRAINT tunnel_audits_bytes_down_check CHECK ((bytes_down >= 0)),
    CONSTRAINT tunnel_audits_bytes_up_check CHECK ((bytes_up >= 0)),
    CONSTRAINT tunnel_audits_local_port_check CHECK (((local_port >= 1) AND (local_port <= 65535))),
    CONSTRAINT tunnel_audits_status_check CHECK ((status = ANY (ARRAY['CREATED'::text, 'CONNECTING'::text, 'ACTIVE'::text, 'CLOSED'::text, 'FAILED'::text, 'LOST'::text]))),
    CONSTRAINT tunnel_audits_target_port_check CHECK (((target_port >= 1) AND (target_port <= 65535)))
);

ALTER TABLE ONLY public.tunnel_audits FORCE ROW LEVEL SECURITY;

CREATE TABLE public.users (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    username text NOT NULL,
    password_hash text NOT NULL,
    role text NOT NULL,
    status text DEFAULT 'active'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    email text,
    last_workspace_id uuid,
    email_verified_at timestamp with time zone,
    CONSTRAINT users_email_check CHECK (email IS NULL OR (length(email) BETWEEN 3 AND 254 AND email LIKE '%@%')),
    CONSTRAINT users_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'user'::text]))),
    CONSTRAINT users_status_check CHECK ((status = ANY (ARRAY['active'::text, 'disabled'::text]))),
    CONSTRAINT users_username_check CHECK (((length(username) >= 1) AND (length(username) <= 100)))
);

CREATE TABLE public.web_access_audits (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    user_id uuid NOT NULL,
    workspace_id uuid NOT NULL,
    resource_id uuid NOT NULL,
    resource_name text NOT NULL,
    resource_slug text NOT NULL,
    service_id uuid NOT NULL,
    node_id uuid NOT NULL,
    profile_revision bigint NOT NULL,
    access_session_id text,
    tunnel_session_id text,
    status text DEFAULT 'CREATED'::text NOT NULL,
    result text,
    close_reason text,
    request_count integer DEFAULT 0 NOT NULL,
    bytes_up bigint DEFAULT 0 NOT NULL,
    bytes_down bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    active_at timestamp with time zone,
    ended_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    placement_id uuid,
    CONSTRAINT web_access_audits_bytes_down_check CHECK ((bytes_down >= 0)),
    CONSTRAINT web_access_audits_bytes_up_check CHECK ((bytes_up >= 0)),
    CONSTRAINT web_access_audits_request_count_check CHECK ((request_count >= 0)),
    CONSTRAINT web_access_audits_status_check CHECK ((status = ANY (ARRAY['CREATED'::text, 'ACTIVE'::text, 'CLOSED'::text, 'FAILED'::text, 'LOST'::text])))
);

ALTER TABLE ONLY public.web_access_audits FORCE ROW LEVEL SECURITY;

CREATE TABLE public.workloads (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    node_id uuid NOT NULL,
    kind text NOT NULL,
    external_id text NOT NULL,
    name text NOT NULL,
    first_seen_at timestamp with time zone NOT NULL,
    last_seen_at timestamp with time zone NOT NULL,
    removed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workloads_kind_check CHECK ((kind = ANY (ARRAY['docker_container'::text, 'docker_compose_project'::text])))
);

ALTER TABLE ONLY public.workloads FORCE ROW LEVEL SECURITY;

CREATE TABLE public.workspace_governance_events (
    id bigint NOT NULL,
    workspace_id uuid,
    action text NOT NULL,
    actor_id uuid NOT NULL,
    previous_owner uuid,
    new_owner uuid,
    detail text DEFAULT ''::text NOT NULL,
    request_id uuid,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_workspace_id uuid,
    deleted_by uuid,
    deleted_at timestamp with time zone,
    CONSTRAINT workspace_governance_events_action_check CHECK ((action = ANY (ARRAY['create'::text, 'offer'::text, 'accept'::text, 'recover'::text, 'cancel'::text, 'freeze_owner'::text, 'request_conversion'::text, 'cancel_conversion'::text, 'approve_conversion'::text, 'delete_unused'::text]))),
    CONSTRAINT workspace_governance_events_check CHECK ((((workspace_id IS NOT NULL) AND (deleted_workspace_id IS NULL) AND (deleted_by IS NULL) AND (deleted_at IS NULL)) OR ((workspace_id IS NULL) AND (action = ANY (ARRAY['create'::text, 'delete_unused'::text])) AND (deleted_workspace_id IS NOT NULL) AND (deleted_by IS NOT NULL) AND (deleted_at IS NOT NULL))))
);

ALTER TABLE ONLY public.workspace_governance_events FORCE ROW LEVEL SECURITY;

ALTER TABLE public.workspace_governance_events ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME public.workspace_governance_events_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE public.workspace_memberships (
    workspace_id uuid NOT NULL,
    user_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.workspace_memberships FORCE ROW LEVEL SECURITY;

CREATE TABLE public.workspaces (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    owner_user_id uuid NOT NULL,
    name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    gateway_origin text DEFAULT ''::text NOT NULL,
    next_owner_id uuid,
    never_used boolean DEFAULT true NOT NULL,
    CONSTRAINT workspaces_name_check CHECK (((length(name) >= 1) AND (length(name) <= 100)))
);

ALTER TABLE ONLY public.access_security_audits
    ADD CONSTRAINT access_security_audits_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.admin_sessions
    ADD CONSTRAINT admin_sessions_pkey PRIMARY KEY (session_hash);

ALTER TABLE ONLY public.agent_upgrade_audits
    ADD CONSTRAINT agent_upgrade_audits_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.business_component_links
    ADD CONSTRAINT business_component_links_pkey PRIMARY KEY (business_id, component_id);

ALTER TABLE ONLY public.business_grouping_rules
    ADD CONSTRAINT business_grouping_rules_pkey PRIMARY KEY (workspace_id, entry_key);

ALTER TABLE ONLY public.businesses
    ADD CONSTRAINT businesses_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.businesses
    ADD CONSTRAINT businesses_workspace_slug_key UNIQUE (workspace_id, slug);

ALTER TABLE ONLY public.cli_access_grant_nonces
    ADD CONSTRAINT cli_access_grant_nonces_pkey PRIMARY KEY (grant_id, nonce);

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.cli_tokens
    ADD CONSTRAINT cli_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.cli_tokens
    ADD CONSTRAINT cli_tokens_token_hash_key UNIQUE (token_hash);

ALTER TABLE ONLY public.component_capabilities
    ADD CONSTRAINT component_capabilities_component_id_type_key UNIQUE (component_id, type);

ALTER TABLE ONLY public.component_capabilities
    ADD CONSTRAINT component_capabilities_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.component_placements
    ADD CONSTRAINT component_placements_legacy_service_id_key UNIQUE (legacy_service_id);

ALTER TABLE ONLY public.component_placements
    ADD CONSTRAINT component_placements_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.components
    ADD CONSTRAINT components_legacy_service_id_key UNIQUE (legacy_service_id);

ALTER TABLE ONLY public.components
    ADD CONSTRAINT components_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.compose_projects
    ADD CONSTRAINT compose_projects_pkey PRIMARY KEY (workload_id);

ALTER TABLE ONLY public.containers
    ADD CONSTRAINT containers_pkey PRIMARY KEY (workload_id);

ALTER TABLE ONLY public.node_ingress_routes
    ADD CONSTRAINT node_ingress_routes_pkey PRIMARY KEY (node_id, source, route_key);

ALTER TABLE ONLY public.node_ingress_sources
    ADD CONSTRAINT node_ingress_sources_pkey PRIMARY KEY (node_id, source, instance);

ALTER TABLE ONLY public.node_metrics
    ADD CONSTRAINT node_metrics_pkey PRIMARY KEY (node_id);

ALTER TABLE ONLY public.node_report_state
    ADD CONSTRAINT node_report_state_pkey PRIMARY KEY (node_id);

ALTER TABLE ONLY public.node_system_services
    ADD CONSTRAINT node_system_services_pkey PRIMARY KEY (node_id, name);

ALTER TABLE ONLY public.node_tokens
    ADD CONSTRAINT node_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.node_tokens
    ADD CONSTRAINT node_tokens_token_hash_key UNIQUE (token_hash);

ALTER TABLE ONLY public.nodes
    ADD CONSTRAINT nodes_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.official_gateway_hours
    ADD CONSTRAINT official_gateway_hours_pkey PRIMARY KEY (workspace_id);

ALTER TABLE ONLY public.passkey_challenges
    ADD CONSTRAINT passkey_challenges_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.passkey_credentials
    ADD CONSTRAINT passkey_credentials_pkey PRIMARY KEY (credential_id);

ALTER TABLE ONLY public.passkey_recovery_codes
    ADD CONSTRAINT passkey_recovery_codes_pkey PRIMARY KEY (user_id, code_hash);

ALTER TABLE ONLY public.platform_mail_audit
    ADD CONSTRAINT platform_mail_audit_pkey PRIMARY KEY (revision);

ALTER TABLE ONLY public.platform_mail_settings
    ADD CONSTRAINT platform_mail_settings_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY public.problems
    ADD CONSTRAINT problems_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.public_account_links
    ADD CONSTRAINT public_account_links_pkey PRIMARY KEY (token_hash);

ALTER TABLE ONLY public.public_mail_limits
    ADD CONSTRAINT public_mail_limits_pkey PRIMARY KEY (scope_hash);

ALTER TABLE ONLY public.resource_http_profiles
    ADD CONSTRAINT resource_http_profiles_pkey PRIMARY KEY (resource_id);

ALTER TABLE ONLY public.resource_identity_transitions
    ADD CONSTRAINT resource_identity_transitions_old_resource_id_placement_id_key UNIQUE (old_resource_id, placement_id);

ALTER TABLE ONLY public.resource_identity_transitions
    ADD CONSTRAINT resource_identity_transitions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.service_candidates
    ADD CONSTRAINT service_candidates_node_id_discovery_key_key UNIQUE (node_id, discovery_key);

ALTER TABLE ONLY public.service_candidates
    ADD CONSTRAINT service_candidates_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.swarm_services
    ADD CONSTRAINT swarm_services_pkey PRIMARY KEY (node_id, service_id);

ALTER TABLE ONLY public.tunnel_audits
    ADD CONSTRAINT tunnel_audits_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_username_key UNIQUE (username);

ALTER TABLE ONLY public.web_access_audits
    ADD CONSTRAINT web_access_audits_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.workloads
    ADD CONSTRAINT workloads_node_id_kind_external_id_key UNIQUE (node_id, kind, external_id);

ALTER TABLE ONLY public.workloads
    ADD CONSTRAINT workloads_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_actor_id_request_id_key UNIQUE (actor_id, request_id);

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.workspace_memberships
    ADD CONSTRAINT workspace_memberships_pkey PRIMARY KEY (workspace_id, user_id);

ALTER TABLE ONLY public.workspaces
    ADD CONSTRAINT workspaces_pkey PRIMARY KEY (id);

CREATE INDEX access_security_audits_user_time ON public.access_security_audits USING btree (user_id, created_at DESC);

CREATE INDEX admin_sessions_expires_at ON public.admin_sessions USING btree (expires_at);

CREATE INDEX agent_upgrade_audits_node_time ON public.agent_upgrade_audits USING btree (node_id, requested_at DESC);

CREATE UNIQUE INDEX business_component_links_primary_unique ON public.business_component_links USING btree (component_id) WHERE is_primary;

CREATE INDEX businesses_workspace ON public.businesses USING btree (workspace_id);

CREATE INDEX cli_access_grants_expiry ON public.cli_access_grants USING btree (expires_at);

CREATE INDEX cli_access_grants_placement_active ON public.cli_access_grants USING btree (placement_id, expires_at) WHERE (revoked_at IS NULL);

CREATE INDEX cli_access_grants_user_active ON public.cli_access_grants USING btree (user_id, expires_at) WHERE (revoked_at IS NULL);

CREATE INDEX cli_tokens_active ON public.cli_tokens USING btree (token_hash) WHERE (revoked_at IS NULL);

CREATE INDEX component_placements_component ON public.component_placements USING btree (component_id);

CREATE INDEX component_placements_node ON public.component_placements USING btree (node_id);

CREATE UNIQUE INDEX component_placements_node_discovery_key ON public.component_placements USING btree (node_id, discovery_key) WHERE (discovery_key IS NOT NULL);

CREATE UNIQUE INDEX components_active_slug_unique ON public.components USING btree (slug) WHERE ((managed_at IS NOT NULL) AND (archived_at IS NULL));

CREATE INDEX components_active_status ON public.components USING btree (status, name) WHERE ((managed_at IS NOT NULL) AND (archived_at IS NULL));

CREATE INDEX components_workspace ON public.components USING btree (workspace_id);

CREATE INDEX containers_compose_project ON public.containers USING btree (compose_project_id);

CREATE INDEX node_ingress_routes_current ON public.node_ingress_routes USING btree (node_id) WHERE (removed_at IS NULL);

CREATE INDEX node_ingress_routes_instance ON public.node_ingress_routes USING btree (node_id, source, source_instance) WHERE (removed_at IS NULL);

CREATE UNIQUE INDEX node_report_id_unique ON public.node_report_state USING btree (last_report_id);

CREATE INDEX node_system_services_current ON public.node_system_services USING btree (node_id) WHERE (removed_at IS NULL);

CREATE UNIQUE INDEX node_tokens_one_active ON public.node_tokens USING btree (node_id) WHERE (revoked_at IS NULL);

CREATE INDEX nodes_observed_source_address ON public.nodes USING btree (observed_source_address) WHERE (observed_source_address IS NOT NULL);

CREATE INDEX nodes_primary_local_address ON public.nodes USING btree (primary_local_address) WHERE (primary_local_address IS NOT NULL);

CREATE INDEX nodes_workspace ON public.nodes USING btree (workspace_id);

CREATE INDEX passkey_challenges_expiry ON public.passkey_challenges USING btree (expires_at);

CREATE INDEX passkey_credentials_user ON public.passkey_credentials USING btree (user_id) WHERE (revoked_at IS NULL);

CREATE INDEX problems_active_severity ON public.problems USING btree (severity, last_observed_at DESC) WHERE (resolved_at IS NULL);

CREATE INDEX problems_current_by_node ON public.problems USING btree (node_id) WHERE (resolved_at IS NULL);

CREATE UNIQUE INDEX problems_one_active_key ON public.problems USING btree (problem_key) WHERE (resolved_at IS NULL);

CREATE INDEX public_account_links_email ON public.public_account_links USING btree (email);

CREATE INDEX public_account_links_expiry ON public.public_account_links USING btree (expires_at);

CREATE UNIQUE INDEX public_account_links_one_binding ON public.public_account_links USING btree (user_id) WHERE (purpose = 'bind'::text);

CREATE INDEX resource_http_profiles_workspace ON public.resource_http_profiles USING btree (workspace_id);

CREATE INDEX service_candidates_component ON public.service_candidates USING btree (classified_component_id) WHERE (classified_component_id IS NOT NULL);

CREATE INDEX service_candidates_pending ON public.service_candidates USING btree (state, last_seen_at DESC);

CREATE INDEX service_candidates_workspace ON public.service_candidates USING btree (workspace_id);

CREATE INDEX tunnel_audits_owner_time ON public.tunnel_audits USING btree (workspace_id, started_at DESC);

CREATE INDEX tunnel_audits_placement_time ON public.tunnel_audits USING btree (placement_id, started_at DESC);

CREATE INDEX tunnel_audits_resource ON public.tunnel_audits USING btree (resource_id, started_at DESC);

CREATE UNIQUE INDEX tunnel_audits_session ON public.tunnel_audits USING btree (tunnel_session_id) WHERE (tunnel_session_id IS NOT NULL);

CREATE UNIQUE INDEX users_email_unique ON public.users USING btree (lower(email)) WHERE (email IS NOT NULL);

CREATE UNIQUE INDEX users_one_admin ON public.users USING btree (role) WHERE (role = 'admin'::text);

CREATE INDEX web_access_audits_open ON public.web_access_audits USING btree (status) WHERE (status = ANY (ARRAY['CREATED'::text, 'ACTIVE'::text]));

CREATE INDEX web_access_audits_placement_time ON public.web_access_audits USING btree (placement_id, created_at DESC);

CREATE INDEX web_access_audits_workspace_time ON public.web_access_audits USING btree (workspace_id, created_at DESC);

CREATE INDEX workloads_current_by_node ON public.workloads USING btree (node_id) WHERE (removed_at IS NULL);

CREATE INDEX workspace_memberships_user ON public.workspace_memberships USING btree (user_id, workspace_id);

CREATE INDEX workspaces_owner ON public.workspaces USING btree (owner_user_id);

CREATE TRIGGER agent_upgrade_audits_workspace_check BEFORE INSERT OR UPDATE ON public.agent_upgrade_audits FOR EACH ROW EXECUTE FUNCTION public.check_agent_upgrade_audit_workspace();

CREATE TRIGGER business_component_workspace_check BEFORE INSERT OR UPDATE ON public.business_component_links FOR EACH ROW EXECUTE FUNCTION public.check_business_link_workspace();

CREATE TRIGGER businesses_workspace_check BEFORE INSERT OR UPDATE ON public.businesses FOR EACH ROW EXECUTE FUNCTION public.check_business_workspace();

CREATE TRIGGER candidates_workspace_check BEFORE INSERT OR UPDATE ON public.service_candidates FOR EACH ROW EXECUTE FUNCTION public.check_candidate_workspace();

CREATE TRIGGER capabilities_workspace_check BEFORE INSERT OR UPDATE ON public.component_capabilities FOR EACH ROW EXECUTE FUNCTION public.check_capability_workspace();

CREATE TRIGGER component_placement_target_generation BEFORE UPDATE ON public.component_placements FOR EACH ROW EXECUTE FUNCTION public.bump_placement_target_generation();

CREATE TRIGGER component_placements_retire_access BEFORE DELETE ON public.component_placements FOR EACH ROW EXECUTE FUNCTION public.retire_deleted_placement_access();

CREATE TRIGGER components_workspace_check BEFORE INSERT OR UPDATE ON public.components FOR EACH ROW EXECUTE FUNCTION public.check_component_workspace();

CREATE TRIGGER invalidate_account_links BEFORE UPDATE OF email, password_hash, status ON public.users FOR EACH ROW EXECUTE FUNCTION public.invalidate_account_links();

CREATE TRIGGER nodes_workspace_check BEFORE INSERT OR UPDATE ON public.nodes FOR EACH ROW EXECUTE FUNCTION public.check_node_workspace();

CREATE TRIGGER placements_workspace_check BEFORE INSERT OR UPDATE ON public.component_placements FOR EACH ROW EXECUTE FUNCTION public.check_placement_workspace();

CREATE TRIGGER resource_http_profiles_check BEFORE INSERT OR UPDATE ON public.resource_http_profiles FOR EACH ROW EXECUTE FUNCTION public.check_resource_http_profile();

CREATE TRIGGER track_governance_use AFTER INSERT ON public.workspace_governance_events FOR EACH ROW WHEN (((new.workspace_id IS NOT NULL) AND (new.action <> 'create'::text))) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_settings_use BEFORE UPDATE OF name,gateway_origin,owner_user_id,next_owner_id ON public.workspaces
    FOR EACH ROW WHEN (OLD.never_used AND (OLD.name,OLD.gateway_origin,OLD.owner_user_id,OLD.next_owner_id)
                        IS DISTINCT FROM (NEW.name,NEW.gateway_origin,NEW.owner_user_id,NEW.next_owner_id))
    EXECUTE FUNCTION public.mark_workspace_settings_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.access_security_audits FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.agent_upgrade_audits FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.business_grouping_rules FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.businesses FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.cli_access_grants FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.components FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.nodes FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.resource_http_profiles FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.resource_identity_transitions FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.service_candidates FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.tunnel_audits FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.web_access_audits FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER track_workspace_use AFTER INSERT OR UPDATE OF workspace_id ON public.workspace_memberships FOR EACH ROW WHEN ((new.workspace_id IS NOT NULL)) EXECUTE FUNCTION public.mark_workspace_in_use();

CREATE TRIGGER tunnel_audits_workspace_check BEFORE INSERT OR UPDATE ON public.tunnel_audits FOR EACH ROW EXECUTE FUNCTION public.check_tunnel_audit_workspace();

CREATE TRIGGER web_access_audits_check BEFORE INSERT OR UPDATE ON public.web_access_audits FOR EACH ROW EXECUTE FUNCTION public.check_web_access_audit();

CREATE TRIGGER zz_component_placements_runtime_state AFTER INSERT OR DELETE OR UPDATE ON public.component_placements FOR EACH ROW EXECUTE FUNCTION public.on_resource_placement_change();

ALTER TABLE ONLY public.access_security_audits
    ADD CONSTRAINT access_security_audits_resource_id_fkey FOREIGN KEY (resource_id) REFERENCES public.components(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.access_security_audits
    ADD CONSTRAINT access_security_audits_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.access_security_audits
    ADD CONSTRAINT access_security_audits_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.admin_sessions
    ADD CONSTRAINT admin_sessions_active_workspace_id_fkey FOREIGN KEY (active_workspace_id) REFERENCES public.workspaces(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.admin_sessions
    ADD CONSTRAINT admin_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.agent_upgrade_audits
    ADD CONSTRAINT agent_upgrade_audits_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.business_component_links
    ADD CONSTRAINT business_component_links_business_id_fkey FOREIGN KEY (business_id) REFERENCES public.businesses(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.business_component_links
    ADD CONSTRAINT business_component_links_component_id_fkey FOREIGN KEY (component_id) REFERENCES public.components(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.business_grouping_rules
    ADD CONSTRAINT business_grouping_rules_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.businesses
    ADD CONSTRAINT businesses_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.cli_access_grant_nonces
    ADD CONSTRAINT cli_access_grant_nonces_grant_id_fkey FOREIGN KEY (grant_id) REFERENCES public.cli_access_grants(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_cli_token_id_fkey FOREIGN KEY (cli_token_id) REFERENCES public.cli_tokens(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_console_session_hash_fkey FOREIGN KEY (console_session_hash) REFERENCES public.admin_sessions(session_hash) ON DELETE SET NULL;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_placement_id_fkey FOREIGN KEY (placement_id) REFERENCES public.component_placements(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_resource_id_fkey FOREIGN KEY (resource_id) REFERENCES public.components(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_access_grants
    ADD CONSTRAINT cli_access_grants_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cli_tokens
    ADD CONSTRAINT cli_tokens_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.component_capabilities
    ADD CONSTRAINT component_capabilities_component_id_fkey FOREIGN KEY (component_id) REFERENCES public.components(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.component_placements
    ADD CONSTRAINT component_placements_component_id_fkey FOREIGN KEY (component_id) REFERENCES public.components(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.component_placements
    ADD CONSTRAINT component_placements_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.components
    ADD CONSTRAINT components_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.compose_projects
    ADD CONSTRAINT compose_projects_workload_id_fkey FOREIGN KEY (workload_id) REFERENCES public.workloads(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.containers
    ADD CONSTRAINT containers_compose_project_id_fkey FOREIGN KEY (compose_project_id) REFERENCES public.compose_projects(workload_id) ON DELETE SET NULL;

ALTER TABLE ONLY public.containers
    ADD CONSTRAINT containers_workload_id_fkey FOREIGN KEY (workload_id) REFERENCES public.workloads(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.node_ingress_routes
    ADD CONSTRAINT node_ingress_routes_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.node_ingress_sources
    ADD CONSTRAINT node_ingress_sources_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.node_metrics
    ADD CONSTRAINT node_metrics_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.node_report_state
    ADD CONSTRAINT node_report_state_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.node_system_services
    ADD CONSTRAINT node_system_services_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.node_tokens
    ADD CONSTRAINT node_tokens_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.nodes
    ADD CONSTRAINT nodes_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.official_gateway_hours
    ADD CONSTRAINT official_gateway_hours_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.passkey_challenges
    ADD CONSTRAINT passkey_challenges_session_hash_fkey FOREIGN KEY (session_hash) REFERENCES public.admin_sessions(session_hash) ON DELETE CASCADE;

ALTER TABLE ONLY public.passkey_challenges
    ADD CONSTRAINT passkey_challenges_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.passkey_credentials
    ADD CONSTRAINT passkey_credentials_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.passkey_recovery_codes
    ADD CONSTRAINT passkey_recovery_codes_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.problems
    ADD CONSTRAINT problems_acknowledged_by_fkey FOREIGN KEY (acknowledged_by) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.problems
    ADD CONSTRAINT problems_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.problems
    ADD CONSTRAINT problems_workload_id_fkey FOREIGN KEY (workload_id) REFERENCES public.workloads(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.public_account_links
    ADD CONSTRAINT public_account_links_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.resource_http_profiles
    ADD CONSTRAINT resource_http_profiles_confirmed_by_user_id_fkey FOREIGN KEY (confirmed_by_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.resource_http_profiles
    ADD CONSTRAINT resource_http_profiles_resource_id_fkey FOREIGN KEY (resource_id) REFERENCES public.components(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.resource_http_profiles
    ADD CONSTRAINT resource_http_profiles_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.resource_identity_transitions
    ADD CONSTRAINT resource_identity_transitions_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.service_candidates
    ADD CONSTRAINT service_candidates_classified_component_id_fkey FOREIGN KEY (classified_component_id) REFERENCES public.components(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.service_candidates
    ADD CONSTRAINT service_candidates_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.service_candidates
    ADD CONSTRAINT service_candidates_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.swarm_services
    ADD CONSTRAINT swarm_services_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.tunnel_audits
    ADD CONSTRAINT tunnel_audits_cli_token_id_fkey FOREIGN KEY (cli_token_id) REFERENCES public.cli_tokens(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.tunnel_audits
    ADD CONSTRAINT tunnel_audits_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.tunnel_audits
    ADD CONSTRAINT tunnel_audits_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_last_workspace_id_fkey FOREIGN KEY (last_workspace_id) REFERENCES public.workspaces(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.workloads
    ADD CONSTRAINT workloads_node_id_fkey FOREIGN KEY (node_id) REFERENCES public.nodes(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES public.users(id);

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_deleted_by_fkey FOREIGN KEY (deleted_by) REFERENCES public.users(id);

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_new_owner_fkey FOREIGN KEY (new_owner) REFERENCES public.users(id);

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_previous_owner_fkey FOREIGN KEY (previous_owner) REFERENCES public.users(id);

ALTER TABLE ONLY public.workspace_governance_events
    ADD CONSTRAINT workspace_governance_events_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id);

ALTER TABLE ONLY public.workspace_memberships
    ADD CONSTRAINT workspace_memberships_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.workspace_memberships
    ADD CONSTRAINT workspace_memberships_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.workspaces
    ADD CONSTRAINT workspaces_next_owner_id_fkey FOREIGN KEY (next_owner_id) REFERENCES public.users(id);

ALTER TABLE ONLY public.workspaces
    ADD CONSTRAINT workspaces_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE public.agent_upgrade_audits ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.business_component_links ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.business_grouping_rules ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.businesses ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.cli_access_grants ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.component_capabilities ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.component_placements ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.components ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.compose_projects ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.containers ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.node_ingress_routes ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.node_ingress_sources ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.node_metrics ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.node_report_state ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.node_system_services ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.node_tokens ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.nodes ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.official_gateway_hours ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.problems ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.resource_http_profiles ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.resource_identity_transitions ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.service_candidates ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.swarm_services ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.tunnel_audits ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.web_access_audits ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.workloads ENABLE ROW LEVEL SECURITY;

CREATE POLICY workspace_access ON public.agent_upgrade_audits USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.business_component_links USING (((EXISTS ( SELECT 1
   FROM public.businesses b
  WHERE (b.id = business_component_links.business_id))) AND (EXISTS ( SELECT 1
   FROM public.components c
  WHERE (c.id = business_component_links.component_id))))) WITH CHECK (((EXISTS ( SELECT 1
   FROM public.businesses b
  WHERE (b.id = business_component_links.business_id))) AND (EXISTS ( SELECT 1
   FROM public.components c
  WHERE (c.id = business_component_links.component_id)))));

CREATE POLICY workspace_access ON public.business_grouping_rules USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.businesses USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.cli_access_grants USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.component_capabilities USING ((EXISTS ( SELECT 1
   FROM public.components c
  WHERE (c.id = component_capabilities.component_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.components c
  WHERE (c.id = component_capabilities.component_id))));

CREATE POLICY workspace_access ON public.component_placements USING (((EXISTS ( SELECT 1
   FROM public.components c
  WHERE (c.id = component_placements.component_id))) AND (EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = component_placements.node_id))))) WITH CHECK (((EXISTS ( SELECT 1
   FROM public.components c
  WHERE (c.id = component_placements.component_id))) AND (EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = component_placements.node_id)))));

CREATE POLICY workspace_access ON public.components USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.compose_projects USING ((EXISTS ( SELECT 1
   FROM public.workloads w
  WHERE (w.id = compose_projects.workload_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.workloads w
  WHERE (w.id = compose_projects.workload_id))));

CREATE POLICY workspace_access ON public.containers USING ((EXISTS ( SELECT 1
   FROM public.workloads w
  WHERE (w.id = containers.workload_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.workloads w
  WHERE (w.id = containers.workload_id))));

CREATE POLICY workspace_access ON public.node_ingress_routes USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_ingress_routes.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_ingress_routes.node_id))));

CREATE POLICY workspace_access ON public.node_ingress_sources USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_ingress_sources.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_ingress_sources.node_id))));

CREATE POLICY workspace_access ON public.node_metrics USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_metrics.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_metrics.node_id))));

CREATE POLICY workspace_access ON public.node_report_state USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_report_state.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_report_state.node_id))));

CREATE POLICY workspace_access ON public.node_system_services USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_system_services.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_system_services.node_id))));

CREATE POLICY workspace_access ON public.node_tokens USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_tokens.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = node_tokens.node_id))));

CREATE POLICY workspace_access ON public.nodes USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.official_gateway_hours USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.problems USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = problems.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = problems.node_id))));

CREATE POLICY workspace_access ON public.resource_http_profiles USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.resource_identity_transitions USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.service_candidates USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.swarm_services USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = swarm_services.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = swarm_services.node_id))));

CREATE POLICY workspace_access ON public.tunnel_audits USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.web_access_audits USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.workloads USING ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = workloads.node_id)))) WITH CHECK ((EXISTS ( SELECT 1
   FROM public.nodes n
  WHERE (n.id = workloads.node_id))));

CREATE POLICY workspace_access ON public.workspace_governance_events USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

CREATE POLICY workspace_access ON public.workspace_memberships USING (public.noderivo_scope_allows(workspace_id)) WITH CHECK (public.noderivo_scope_allows(workspace_id));

ALTER TABLE public.workspace_governance_events ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.workspace_memberships ENABLE ROW LEVEL SECURITY;

INSERT INTO public.platform_mail_settings DEFAULT VALUES;
