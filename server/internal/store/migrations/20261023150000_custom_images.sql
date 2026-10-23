-- +goose Up
-- 自定义镜像（PRD §9.6，D-081，plan-custom-images.md 第七节；CI1 只建数据模型与接口，构建、仓库与实例接入在后续 PR）。
-- 镜像定义 → 不可变修订（结构化规范、渲染出的 Dockerfile、审批状态）→ 构建（修订 × Runtime 版本 × 架构，产物按 digest 固定）。
-- project_id 为空表示租户公用镜像，否则是该项目的项目自用镜像。全部租户表 ENABLE + FORCE RLS。
CREATE TABLE custom_images (
    id                  text PRIMARY KEY,
    tenant_id           text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id          text REFERENCES projects (id) ON DELETE CASCADE,
    key                 text NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name                text NOT NULL CHECK (name <> ''),
    description         text NOT NULL DEFAULT '',
    status              text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'deprecated')),
    -- 当前发布的修订号（CI4 发布）；外键在修订表创建后添加。
    published_revision  integer,
    auto_rebuild        boolean NOT NULL DEFAULT true,
    -- 租户公用镜像的可用项目；空数组表示全部项目。项目自用镜像只属于自己的项目。
    allowed_project_ids text[] NOT NULL DEFAULT '{}',
    -- 在线验证用的项目与所有者（{"project_id": "...", "owner_id": "..."}，CI4 使用）。
    verification        jsonb NOT NULL DEFAULT '{}',
    created_by          text REFERENCES users (id) ON DELETE SET NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, key),
    CHECK (project_id IS NULL OR allowed_project_ids = '{}')
);
CREATE INDEX custom_images_tenant_project ON custom_images (tenant_id, project_id);
CREATE INDEX custom_images_project ON custom_images (project_id) WHERE project_id IS NOT NULL;
CREATE INDEX custom_images_created_by ON custom_images (created_by);

-- 修订不可变：规范、规范摘要与渲染结果在创建时确定，之后只改审批状态。
-- approval_status：租户公用镜像为 not_required；项目自用镜像按租户策略为 pending（等待租户管理员审批）、
-- 由租户管理员创建时直接为 approved。reviewed_by / reviewed_at 记录审批人（批准或驳回）。
CREATE TABLE custom_image_revisions (
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id      text REFERENCES projects (id) ON DELETE CASCADE,
    custom_image_id text NOT NULL REFERENCES custom_images (id) ON DELETE CASCADE,
    revision        integer NOT NULL CHECK (revision > 0),
    spec            jsonb NOT NULL,
    spec_hash       text NOT NULL CHECK (spec_hash ~ '^[0-9a-f]{64}$'),
    dockerfile      text NOT NULL,
    approval_status text NOT NULL CHECK (approval_status IN ('not_required', 'pending', 'approved', 'rejected')),
    reviewed_by     text REFERENCES users (id) ON DELETE SET NULL,
    reviewed_at     timestamptz,
    reject_reason   text NOT NULL DEFAULT '',
    created_by      text REFERENCES users (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (custom_image_id, revision),
    CHECK ((approval_status IN ('approved', 'rejected')) = (reviewed_at IS NOT NULL)),
    CHECK ((approval_status = 'rejected') = (reject_reason <> ''))
);
CREATE INDEX custom_image_revisions_tenant ON custom_image_revisions (tenant_id, custom_image_id);
CREATE INDEX custom_image_revisions_pending ON custom_image_revisions (tenant_id) WHERE approval_status = 'pending';
CREATE INDEX custom_image_revisions_project ON custom_image_revisions (project_id) WHERE project_id IS NOT NULL;
CREATE INDEX custom_image_revisions_reviewed_by ON custom_image_revisions (reviewed_by);
CREATE INDEX custom_image_revisions_created_by ON custom_image_revisions (created_by);
ALTER TABLE custom_images ADD CONSTRAINT custom_images_published_revision
    FOREIGN KEY (id, published_revision) REFERENCES custom_image_revisions (custom_image_id, revision);
CREATE INDEX custom_images_published ON custom_images (id, published_revision) WHERE published_revision IS NOT NULL;

-- 构建：一个修订 × 一个 Runtime 版本 × 一个架构的一次构建。builder_* 指向构建机（登记在系统租户名下，跨租户引用只用于记录）。
-- error 只存固定文案（不含构建日志）；verification_id 指向 CI4 的镜像验证记录（平台元数据，不加外键）。
CREATE TABLE custom_image_builds (
    id                  text PRIMARY KEY,
    tenant_id           text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id          text REFERENCES projects (id) ON DELETE CASCADE,
    custom_image_id     text NOT NULL,
    revision            integer NOT NULL,
    runtime_version_id  text NOT NULL REFERENCES runtime_versions (id),
    base_image_ref      text NOT NULL CHECK (base_image_ref LIKE '%@sha256:%'),
    platform            text NOT NULL DEFAULT 'linux/amd64' CHECK (platform IN ('linux/amd64', 'linux/arm64')),
    trigger             text NOT NULL CHECK (trigger IN ('manual', 'revision', 'runtime_published', 'runtime_blocked', 'rescan')),
    status              text NOT NULL DEFAULT 'queued' CHECK (status IN (
        'queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying',
        'succeeded', 'failed', 'rejected', 'cancelled', 'pruned')),
    error_code          text NOT NULL DEFAULT '',
    error               text NOT NULL DEFAULT '',
    image_ref           text NOT NULL DEFAULT '' CHECK (image_ref = '' OR image_ref LIKE '%@sha256:%'),
    layers              jsonb NOT NULL DEFAULT '[]',
    added_bytes         bigint NOT NULL DEFAULT 0 CHECK (added_bytes >= 0),
    scan_status         text NOT NULL DEFAULT 'pending' CHECK (scan_status IN ('pending', 'passed', 'blocked', 'waived', 'failed')),
    scan_summary        jsonb NOT NULL DEFAULT '{}',
    scan_db_version     text NOT NULL DEFAULT '',
    -- 豁免（{"by": "usr_…", "reason": "...", "at": "..."}），只对本次构建有效。
    scan_waiver         jsonb,
    verification_status text NOT NULL DEFAULT 'pending' CHECK (verification_status IN ('pending', 'skipped', 'running', 'passed', 'failed')),
    verification_id     text,
    stripped_files      jsonb NOT NULL DEFAULT '[]',
    builder_target_id   text REFERENCES execution_targets (id) ON DELETE SET NULL,
    builder_node_id     text REFERENCES target_nodes (id) ON DELETE SET NULL,
    log_bytes           bigint NOT NULL DEFAULT 0 CHECK (log_bytes >= 0),
    log_truncated       boolean NOT NULL DEFAULT false,
    started_at          timestamptz,
    finished_at         timestamptz,
    created_by          text REFERENCES users (id) ON DELETE SET NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (custom_image_id, revision) REFERENCES custom_image_revisions (custom_image_id, revision) ON DELETE CASCADE,
    CHECK (status <> 'succeeded' OR image_ref <> '')
);
CREATE INDEX custom_image_builds_tenant_image ON custom_image_builds (tenant_id, custom_image_id, created_at DESC, id DESC);
CREATE INDEX custom_image_builds_revision ON custom_image_builds (custom_image_id, revision);
CREATE INDEX custom_image_builds_runtime ON custom_image_builds (runtime_version_id);
CREATE INDEX custom_image_builds_project ON custom_image_builds (project_id) WHERE project_id IS NOT NULL;
CREATE INDEX custom_image_builds_builder_target ON custom_image_builds (builder_target_id) WHERE builder_target_id IS NOT NULL;
CREATE INDEX custom_image_builds_builder_node ON custom_image_builds (builder_node_id) WHERE builder_node_id IS NOT NULL;
CREATE INDEX custom_image_builds_created_by ON custom_image_builds (created_by);
-- 同一（镜像、修订、Runtime 版本、架构）最多一个进行中的构建。
CREATE UNIQUE INDEX custom_image_builds_in_progress ON custom_image_builds (custom_image_id, revision, runtime_version_id, platform)
    WHERE status IN ('queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying');

-- 构建日志（构建命令输出，属于租户数据，不是会话内容）：按 seq 递增的 ≤ 64 KiB 分块，只追加，30 天后由清扫任务删除。
CREATE TABLE custom_image_build_logs (
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    build_id   text NOT NULL REFERENCES custom_image_builds (id) ON DELETE CASCADE,
    seq        integer NOT NULL CHECK (seq >= 0),
    chunk      bytea NOT NULL CHECK (octet_length(chunk) <= 65536),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (build_id, seq)
);
CREATE INDEX custom_image_build_logs_tenant ON custom_image_build_logs (tenant_id, build_id);
CREATE INDEX custom_image_build_logs_created ON custom_image_build_logs (created_at);

-- 平台仓库的机器人凭据（CI2）：按"执行目标 × 租户"签发，只存哈希；目标删除时随之删除，租户停用时吊销。
CREATE TABLE registry_robot_credentials (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    target_id   text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    username    text NOT NULL UNIQUE,
    secret_hash text NOT NULL,
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX registry_robot_credentials_tenant_target ON registry_robot_credentials (tenant_id, target_id);
CREATE INDEX registry_robot_credentials_target ON registry_robot_credentials (target_id);

-- 实例使用的镜像（CI5）。custom_image_id 用默认的 NO ACTION 而不是 RESTRICT：仍被实例引用的镜像不能删除，
-- 但删除租户或项目时级联删除实例与镜像，NO ACTION 在语句结束时才检查，不受级联顺序影响。
-- pending_image 非空表示有待生效的镜像变更：{"custom_image_id": "cim_…"} 或 {"custom_image_id": null}（换回标准镜像）。
ALTER TABLE agent_instances
    ADD COLUMN custom_image_id text REFERENCES custom_images (id),
    ADD COLUMN custom_image_build_id text REFERENCES custom_image_builds (id),
    ADD COLUMN pending_image jsonb;
CREATE INDEX agent_instances_custom_image ON agent_instances (custom_image_id) WHERE custom_image_id IS NOT NULL;
CREATE INDEX agent_instances_custom_image_build ON agent_instances (custom_image_build_id) WHERE custom_image_build_id IS NOT NULL;

-- 项目默认镜像与是否允许成员选择（CI5）。
ALTER TABLE projects
    ADD COLUMN default_custom_image_id text REFERENCES custom_images (id) ON DELETE SET NULL,
    ADD COLUMN member_image_choice boolean NOT NULL DEFAULT true;
CREATE INDEX projects_default_custom_image ON projects (default_custom_image_id) WHERE default_custom_image_id IS NOT NULL;

-- 租户默认镜像与镜像策略（{"require_project_approval": true}；缺省键取默认值，见 domain.ParseImagePolicy）。
ALTER TABLE tenants
    ADD COLUMN default_custom_image_id text REFERENCES custom_images (id) ON DELETE SET NULL,
    ADD COLUMN image_policy jsonb NOT NULL DEFAULT '{}';
CREATE INDEX tenants_default_custom_image ON tenants (default_custom_image_id) WHERE default_custom_image_id IS NOT NULL;

-- 镜像构建的平台设置（限额、扫描下限、日志保留，见 domain.ParseImageBuildSettings）。总开关是部署配置 image_build.enabled。
ALTER TABLE platform_settings ADD COLUMN image_build jsonb NOT NULL DEFAULT '{}';

-- 构建机（CI3）：role = builder 的目标不运行实例；单租户部署可把租户机器标记 build_enabled 兼作构建机。
ALTER TABLE execution_targets
    ADD COLUMN role text NOT NULL DEFAULT 'instances' CHECK (role IN ('instances', 'builder')),
    ADD COLUMN build_enabled boolean NOT NULL DEFAULT false;

-- 默认套餐的镜像配额（第 45 项）：10 个镜像、20 GiB 镜像存储（只计新增层）、每月 600 构建分钟。
UPDATE plans SET default_quotas = '{"custom_images": 10, "image_storage_gib": 20, "image_build_minutes": 600}'::jsonb || default_quotas
WHERE id = 'pln_default';

-- 构建与镜像存储计量（CI3 / CI4）。
ALTER TABLE usage_events DROP CONSTRAINT usage_events_kind_check;
ALTER TABLE usage_events ADD CONSTRAINT usage_events_kind_check
    CHECK (kind IN ('running', 'wake', 'storage', 'snapshot_storage', 'image_build', 'image_storage'));
ALTER TABLE usage_records DROP CONSTRAINT usage_records_metric_check;
ALTER TABLE usage_records ADD CONSTRAINT usage_records_metric_check CHECK (metric IN (
    'instance_running_seconds', 'vcpu_seconds', 'memory_gib_seconds', 'storage_gib_hours', 'wake_count',
    'snapshot_storage_gib_hours', 'image_build_seconds', 'image_build_vcpu_seconds', 'image_storage_gib_hours'));

ALTER TABLE custom_images ENABLE ROW LEVEL SECURITY;
ALTER TABLE custom_images FORCE ROW LEVEL SECURITY;
CREATE POLICY custom_images_scope ON custom_images USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE custom_image_revisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE custom_image_revisions FORCE ROW LEVEL SECURITY;
CREATE POLICY custom_image_revisions_scope ON custom_image_revisions USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE custom_image_builds ENABLE ROW LEVEL SECURITY;
ALTER TABLE custom_image_builds FORCE ROW LEVEL SECURITY;
CREATE POLICY custom_image_builds_scope ON custom_image_builds USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE custom_image_build_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE custom_image_build_logs FORCE ROW LEVEL SECURITY;
CREATE POLICY custom_image_build_logs_scope ON custom_image_build_logs USING (app_platform_scope() OR tenant_id = app_tenant_id());
-- 日志只追加：应用账号不能修改已写入的分块（删除由清扫任务执行）。
REVOKE UPDATE ON custom_image_build_logs FROM opengent_app;
ALTER TABLE registry_robot_credentials ENABLE ROW LEVEL SECURITY;
ALTER TABLE registry_robot_credentials FORCE ROW LEVEL SECURITY;
CREATE POLICY registry_robot_credentials_scope ON registry_robot_credentials USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DELETE FROM usage_records WHERE metric IN ('image_build_seconds', 'image_build_vcpu_seconds', 'image_storage_gib_hours');
DELETE FROM usage_events WHERE kind IN ('image_build', 'image_storage');
ALTER TABLE usage_records DROP CONSTRAINT usage_records_metric_check;
ALTER TABLE usage_records ADD CONSTRAINT usage_records_metric_check CHECK (metric IN (
    'instance_running_seconds', 'vcpu_seconds', 'memory_gib_seconds', 'storage_gib_hours', 'wake_count',
    'snapshot_storage_gib_hours'));
ALTER TABLE usage_events DROP CONSTRAINT usage_events_kind_check;
ALTER TABLE usage_events ADD CONSTRAINT usage_events_kind_check
    CHECK (kind IN ('running', 'wake', 'storage', 'snapshot_storage'));
UPDATE plans SET default_quotas = default_quotas - 'custom_images' - 'image_storage_gib' - 'image_build_minutes';
ALTER TABLE execution_targets DROP COLUMN build_enabled, DROP COLUMN role;
ALTER TABLE platform_settings DROP COLUMN image_build;
ALTER TABLE tenants DROP COLUMN image_policy, DROP COLUMN default_custom_image_id;
ALTER TABLE projects DROP COLUMN member_image_choice, DROP COLUMN default_custom_image_id;
ALTER TABLE agent_instances DROP COLUMN pending_image, DROP COLUMN custom_image_build_id, DROP COLUMN custom_image_id;
DROP TABLE registry_robot_credentials;
DROP TABLE custom_image_build_logs;
DROP TABLE custom_image_builds;
ALTER TABLE custom_images DROP CONSTRAINT custom_images_published_revision;
DROP TABLE custom_image_revisions;
DROP TABLE custom_images;
