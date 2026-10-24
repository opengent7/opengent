import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

type Image = components["schemas"]["CustomImage"];
type Revision = components["schemas"]["CustomImageRevision"];
type Build = components["schemas"]["CustomImageBuild"];
type Spec = components["schemas"]["CustomImageSpec"];
type Vulnerability = components["schemas"]["CustomImageVulnerability"];
type PolicyView = components["schemas"]["TenantImagePolicyView"];
type TenantPolicy = components["schemas"]["TenantImagePolicy"];
type BuildSettings = components["schemas"]["ImageBuildSettings"];
type ProjectImage = components["schemas"]["ProjectImage"];
type PlatformBuild = components["schemas"]["PlatformImageBuild"];

/**
 * 自定义镜像接口的模拟（叠加在 mockApi 之上，后注册的路由先匹配，未处理的请求交回 mockApi）。渲染与服务端的
 * domain.RenderCustomImage 形状一致但只覆盖用例用到的部分；构建排队后日志经 SSE 回放并以 built 结束。扫描、豁免、发布、
 * 弃用、租户镜像策略与平台构建设置按服务端规则的简化版本处理（发布要求修订有成功的构建，否则按最近一次构建返回
 * IMAGE_SCAN_BLOCKED 或 IMAGE_NOT_READY）。项目可选镜像与默认镜像（`listProjectImages` / `updateProject`）按 CI5 的规则
 * 计算：已发布、未弃用、对项目可用；`updateProject` 记录后交回 mockApi 更新项目。平台构建队列由构建记录映射到租户 acme。
 */
export type ImageMockState = {
  images: Image[];
  revisions: Record<string, Revision[]>;
  builds: Build[];
  writes: { key: string; body: Record<string, unknown> }[];
  /** :build 返回的错误（例如构建服务未开启），清除前一直返回（SDK 会对 503 重试）。 */
  buildError?: { status: number; code: string };
  /** 构建的漏洞明细（扫描报告）。 */
  findings: Record<string, Vulnerability[]>;
  policy: PolicyView;
  buildSettings: BuildSettings;
  /** 项目默认镜像（`updateProject`，项目详情的"镜像"标签）。 */
  projectDefaults: Record<string, string | undefined>;
  memberImageChoice: Record<string, boolean>;
  standardImageChoice: Record<string, boolean>;
  tenantDefault?: string;
};

const FLOOR = { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: true } as const;

/** 已有一个镜像（r1），其构建被扫描阻断：新增层的 lodash 4.17.11 有修复版本的 CRITICAL 漏洞。 */
export function seedBlockedImage(state: ImageMockState): { image: Image; build: Build } {
  const spec: Spec = { version: 1, npm: ["lodash@4.17.11"] };
  const image: Image = {
    id: "cim_seed",
    key: "web-tools",
    name: "Web tools",
    description: "",
    scope: "tenant",
    status: "active",
    latest_revision: 1,
    pending_revisions: 0,
    auto_rebuild: true,
    allowed_project_ids: [],
    verification: {},
    created_by: "usr_1",
    created_at: NOW,
    updated_at: NOW,
  };
  const build: Build = {
    id: "cib_seed",
    custom_image_id: image.id,
    revision: 1,
    runtime_version_id: "rtv_1",
    base_image_ref: BASE,
    platform: "linux/amd64",
    trigger: "revision",
    status: "rejected",
    error_code: "IMAGE_SCAN_BLOCKED",
    error: "",
    image_ref: `${BASE.replace("runtime", "t-acme/web-tools")}`,
    added_bytes: 12 * 1024 * 1024,
    scan_status: "blocked",
    scan_summary: {
      added: { CRITICAL: 1, HIGH: 0, MEDIUM: 0, LOW: 0, UNKNOWN: 0 },
      base: { CRITICAL: 0, HIGH: 2, MEDIUM: 5, LOW: 9, UNKNOWN: 0 },
      blocking: 1,
      policy: FLOOR,
      db_updated_at: "2026-10-23T07:12:39Z",
      db_stale: false,
      java_db: true,
    },
    scan_db_version: "2026-10-23T07:12:39Z",
    scanned_at: NOW,
    verification_status: "pending",
    stripped_files: ["/usr/bin/newgrp"],
    log_bytes: 0,
    log_truncated: false,
    build_seconds: 140,
    started_at: NOW,
    finished_at: NOW,
    created_by: "usr_1",
    created_at: NOW,
    updated_at: NOW,
  };
  state.images.push(image);
  state.revisions[image.id] = [
    {
      custom_image_id: image.id,
      revision: 1,
      spec,
      spec_hash: "9f1c",
      dockerfile: render(spec),
      approval_status: "not_required",
      reject_reason: "",
      created_by: "usr_1",
      created_at: NOW,
    },
  ];
  state.builds.unshift(build);
  state.findings[build.id] = [
    {
      id: "CVE-2019-10744",
      pkg: "lodash",
      installed: "4.17.11",
      fixed: "4.17.12",
      severity: "CRITICAL",
      status: "fixed",
      layer: "added",
      target: "Node.js",
      type: "node-pkg",
      title: "nodejs-lodash: prototype pollution in defaultsDeep function",
    },
    {
      id: "CVE-2023-4911",
      pkg: "libc6",
      installed: "2.36-9",
      fixed: "",
      severity: "HIGH",
      status: "affected",
      layer: "base",
      target: "debian 12",
      type: "debian",
      title: "glibc: buffer overflow in ld.so",
    },
  ];
  return { image, build };
}

const NOW = "2026-10-23T08:00:00Z";
const BASE = "registry.example.com/opengent/runtime@sha256:7f48";

export const LOG_LINES = [
  "[prepare] pulling base image\n",
  "#5 [2/3] RUN apt-get update && apt-get install -y 'postgresql-client'\n",
  "[publish] pushed staging tag\n",
];

function render(spec: Spec): string {
  const lines = ["FROM base", "USER root"];
  if (spec.apt?.length) {
    lines.push(
      `RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ${spec.apt.map((p) => `'${p}'`).join(" ")} && rm -rf /var/lib/apt/lists/*`,
    );
  }
  for (const cmd of spec.run ?? [])
    lines.push(`RUN ["/bin/bash", "-eo", "pipefail", "-c", ${JSON.stringify(cmd)}]`);
  lines.push(
    "# OpenGent platform seal (not editable).",
    "USER root",
    'ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]',
  );
  return `${lines.join("\n")}\n`;
}

export async function mockCustomImages(page: Page): Promise<ImageMockState> {
  const state: ImageMockState = {
    images: [],
    revisions: {},
    builds: [],
    writes: [],
    findings: {},
    policy: {
      require_project_approval: true,
      scan_block_severity: "CRITICAL",
      scan_block_unfixed: false,
      allow_scan_waiver: true,
      effective: FLOOR,
      platform_floor: FLOOR,
      build_before_approval: true,
      secret_scan_scope: "files_env_run",
      verification_mode: "first_build_per_revision",
      require_tenant_image_verification: false,
      blocked_runtime_action: "fallback",
      blocked_runtime_grace_hours: 24,
      upgrade_when_image_not_ready: "error",
      revision_rollout: "on_next_start",
      effective_switches: {
        verification_mode: "first_build_per_revision",
        blocked_runtime_action: "fallback",
        blocked_runtime_grace_hours: 24,
      },
      switch_floor: {
        verification_min_mode: "first_build_per_revision",
        allow_blocked_runtime_stay: false,
        blocked_runtime_max_grace_hours: 24,
      },
    },
    buildSettings: {
      max_concurrent_per_tenant: 1,
      build_timeout_minutes: 30,
      total_timeout_minutes: 45,
      cpu_cores: 2,
      memory_gib: 4,
      disk_gib: 20,
      max_added_gib: 4,
      log_mib: 10,
      log_retention_days: 30,
      platforms: ["linux/amd64"],
      allow_scan_waiver: true,
      scan_min_block_severity: "CRITICAL",
      scan_block_unfixed: false,
      verification_min_mode: "first_build_per_revision",
      allow_blocked_runtime_stay: false,
      blocked_runtime_max_grace_hours: 24,
      super_admin_tenant_image_access: "full",
      audit_registry_tokens: false,
      notify_existing_k8s_warnings: false,
      node_image_gc: {
        min_idle_minutes: 60,
        max_idle_hours: 168,
        max_cache_gib: 20,
        rootfs_unreferenced_hours: 24,
      },
    },
    projectDefaults: {},
    memberImageChoice: {},
    standardImageChoice: {},
  };
  let seq = 0;
  /** 对项目可选的镜像（与服务端 domain.ImageOption 一致）。 */
  const selectable = (project: string): ProjectImage[] =>
    state.images
      .filter(
        (img) =>
          img.status === "active" &&
          img.published_revision !== undefined &&
          (img.scope === "tenant"
            ? img.allowed_project_ids.length === 0 || img.allowed_project_ids.includes(project)
            : img.project_id === project),
      )
      .map((img) => ({
        id: img.id,
        key: img.key,
        name: img.name,
        description: img.description,
        scope: img.scope,
        published_revision: img.published_revision!,
      }));
  const id = (prefix: string) => `${prefix}_${++seq}`;

  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const key = `${req.method()} ${path}`;
    const body = () => {
      const b = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      state.writes.push({ key, body: b });
      return b;
    };
    const json = (status: number, payload?: unknown) =>
      route.fulfill({
        status,
        contentType: "application/json",
        body: payload === undefined ? "" : JSON.stringify(payload),
      });
    const error = (status: number, code: string) =>
      json(status, { error: { code, message: code, request_id: "req_test" } });
    let m: RegExpExecArray | null;

    if (key === "GET /runtimes") {
      return json(200, {
        items: [
          {
            id: "rtv_1",
            version: "rt-1.4.0",
            image: BASE,
            t3_version: "0.0.46",
            runtime_agent_version: "0.1.0",
            min_client_version: "",
            agent_constraints: {},
            features: [],
            status: "published",
            is_default: true,
            blocked_reason: "",
            created_at: NOW,
          },
        ],
      });
    }
    if (/^\/tenants\/[^/]+\/image-policy$/.test(path)) {
      if (req.method() === "PUT") {
        const b = body() as TenantPolicy;
        // 镜像开关可以省略（保持当前值）；实际执行的开关按平台限制收紧（与服务端 EffectiveImageSwitches 一致的简化版）。
        const next = { ...state.policy, ...b };
        const floor = next.switch_floor;
        const rank = ["never", "first_build_per_revision", "every_build"];
        state.policy = {
          ...next,
          effective: {
            block_severity: b.scan_block_severity,
            block_unfixed: b.scan_block_unfixed,
            allow_waiver: b.allow_scan_waiver,
          },
          effective_switches: {
            verification_mode:
              rank.indexOf(next.verification_mode) < rank.indexOf(floor.verification_min_mode)
                ? floor.verification_min_mode
                : next.verification_mode,
            blocked_runtime_action:
              next.blocked_runtime_action === "stay" && floor.allow_blocked_runtime_stay
                ? "stay"
                : "fallback",
            blocked_runtime_grace_hours: Math.min(
              next.blocked_runtime_grace_hours,
              floor.blocked_runtime_max_grace_hours,
            ),
          },
        };
      }
      return json(200, state.policy);
    }
    if (path === "/platform/image-build-settings") {
      if (req.method() === "PUT")
        state.buildSettings = { ...state.buildSettings, ...(body() as BuildSettings) };
      return json(200, state.buildSettings);
    }
    if ((m = /^GET \/projects\/([^/:]+)\/images$/.exec(key))) {
      const project = m[1]!;
      const items = selectable(project);
      const pd = state.projectDefaults[project];
      const td = state.tenantDefault;
      const usable = (id?: string) => id !== undefined && items.some((x) => x.id === id);
      return json(200, {
        items,
        ...(pd ? { project_default_custom_image_id: pd } : {}),
        ...(td ? { tenant_default_custom_image_id: td } : {}),
        effective_default: usable(pd)
          ? { custom_image_id: pd, source: "project_default" }
          : usable(td)
            ? { custom_image_id: td, source: "tenant_default" }
            : { source: "standard" },
        member_image_choice: state.memberImageChoice[project] ?? true,
        can_choose: true,
        standard_image_choice: state.standardImageChoice[project] ?? false,
        can_choose_standard: true,
      });
    }
    if ((m = /^PATCH \/projects\/([^/:]+)$/.exec(key))) {
      const project = m[1]!;
      const b = body();
      if ("default_custom_image_id" in b) {
        const id = b.default_custom_image_id as string | null;
        if (id && !selectable(project).some((x) => x.id === id)) {
          return json(400, {
            error: {
              code: "INVALID_ARGUMENT",
              message: "not selectable",
              details: { field: "default_custom_image_id", reason: "not_published" },
              request_id: "req_test",
            },
          });
        }
        state.projectDefaults[project] = id ?? undefined;
      }
      if (typeof b.member_image_choice === "boolean") {
        state.memberImageChoice[project] = b.member_image_choice;
      }
      if (typeof b.standard_image_choice === "boolean") {
        state.standardImageChoice[project] = b.standard_image_choice;
      }
      return route.fallback();
    }
    if (/^PATCH \/tenants\/[^/:]+$/.test(key)) {
      const b = body();
      if ("default_custom_image_id" in b) {
        state.tenantDefault = (b.default_custom_image_id as string | null) ?? undefined;
      }
      return route.fallback();
    }
    if (key === "GET /platform/image-builds") {
      const items: PlatformBuild[] = state.builds.map((b) => {
        const img = state.images.find((x) => x.id === b.custom_image_id);
        return {
          id: b.id,
          tenant_id: "tnt_acme",
          tenant_slug: "acme",
          tenant_name: "Acme",
          custom_image_id: b.custom_image_id,
          custom_image_key: img?.key ?? "",
          custom_image_name: img?.name ?? "",
          revision: b.revision,
          runtime_version_id: b.runtime_version_id,
          runtime_version: "rt-1.4.0",
          platform: b.platform,
          trigger: b.trigger,
          status: b.status,
          error_code: b.error_code,
          scan_status: b.scan_status,
          verification_status: b.verification_status,
          added_bytes: b.added_bytes,
          build_seconds: b.build_seconds ?? 0,
          created_at: b.created_at,
          updated_at: b.updated_at,
        };
      });
      const statuses = url.searchParams.getAll("status");
      return json(200, {
        items: statuses.length ? items.filter((x) => statuses.includes(x.status)) : items,
      });
    }
    if (!path.startsWith("/custom-image")) return route.fallback();

    if (key === "POST /custom-images:render") {
      const spec = body().spec as Spec;
      return json(200, {
        valid: true,
        violations: [],
        dockerfile: render(spec),
        profile_script: "",
        spec_hash: "5b0c6f1d2a6a4e3b9c8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9e8f7a6b",
      });
    }
    if (key === "GET /custom-images") return json(200, { items: state.images });
    if (key === "POST /custom-images") {
      const b = body();
      const img: Image = {
        id: id("cim"),
        key: String(b.key),
        name: String(b.name),
        description: String(b.description ?? ""),
        scope: b.project_id ? "project" : "tenant",
        ...(b.project_id ? { project_id: String(b.project_id) } : {}),
        status: "active",
        latest_revision: 1,
        pending_revisions: 0,
        auto_rebuild: b.auto_rebuild !== false,
        allowed_project_ids: (b.allowed_project_ids as string[]) ?? [],
        verification: {},
        created_by: "usr_1",
        created_at: NOW,
        updated_at: NOW,
      };
      state.images.push(img);
      const spec = b.spec as Spec;
      state.revisions[img.id] = [
        {
          custom_image_id: img.id,
          revision: 1,
          spec,
          spec_hash: "5b0c6f1d",
          dockerfile: render(spec),
          approval_status: "not_required",
          reject_reason: "",
          created_by: "usr_1",
          created_at: NOW,
        },
      ];
      return json(201, img);
    }
    if ((m = /^POST \/custom-images\/([^/:]+):build$/.exec(key))) {
      const img = state.images.find((x) => x.id === m![1]);
      if (!img) return error(404, "NOT_FOUND");
      const b = body();
      if (state.buildError) return error(state.buildError.status, state.buildError.code);
      const build: Build = {
        id: id("cib"),
        custom_image_id: img.id,
        revision: typeof b.revision === "number" ? b.revision : img.latest_revision,
        runtime_version_id: "rtv_1",
        base_image_ref: BASE,
        platform: "linux/amd64",
        trigger: "manual",
        status: "queued",
        error_code: "",
        error: "",
        image_ref: "",
        added_bytes: 0,
        scan_status: "pending",
        scan_summary: {},
        verification_status: "pending",
        stripped_files: [],
        log_bytes: 0,
        log_truncated: false,
        created_by: "usr_1",
        created_at: NOW,
        updated_at: NOW,
      };
      state.builds.unshift(build);
      return json(202, build);
    }
    if ((m = /^POST \/custom-images\/([^/:]+):publish$/.exec(key))) {
      const img = state.images.find((x) => x.id === m![1]);
      if (!img) return error(404, "NOT_FOUND");
      const revision = Number(body().revision);
      const builds = state.builds.filter(
        (x) => x.custom_image_id === img.id && x.revision === revision,
      );
      if (!builds.some((x) => x.status === "succeeded")) {
        const latest = builds[0];
        if (latest?.status === "rejected" && latest.error_code === "IMAGE_SCAN_BLOCKED") {
          return json(409, {
            error: {
              code: "IMAGE_SCAN_BLOCKED",
              message: "blocked",
              details: { revision, build_id: latest.id },
              request_id: "req_test",
            },
          });
        }
        return json(409, {
          error: {
            code: "IMAGE_NOT_READY",
            message: "not ready",
            details: { revision, build_status: latest?.status ?? "" },
            request_id: "req_test",
          },
        });
      }
      Object.assign(img, { published_revision: revision, status: "active", updated_at: NOW });
      return json(200, img);
    }
    if ((m = /^POST \/custom-images\/([^/:]+):deprecate$/.exec(key))) {
      const img = state.images.find((x) => x.id === m![1]);
      if (!img) return error(404, "NOT_FOUND");
      if (img.status === "deprecated") return error(409, "INVALID_STATE");
      img.status = "deprecated";
      return json(200, img);
    }
    if ((m = /^GET \/custom-image-builds\/([^/:]+)\/scan$/.exec(key))) {
      const build = state.builds.find((x) => x.id === m![1]);
      if (!build) return error(404, "NOT_FOUND");
      const items = state.findings[build.id] ?? [];
      return json(200, {
        build_id: build.id,
        scan_status: build.scan_status,
        scan_db_version: build.scan_db_version ?? "",
        scanned_at: build.scanned_at,
        summary: build.scan_summary,
        ...(build.scan_waiver ? { waiver: build.scan_waiver } : {}),
        total: items.length,
        truncated: false,
        vulnerabilities: items,
      });
    }
    if ((m = /^POST \/custom-image-builds\/([^/:]+):waive-scan$/.exec(key))) {
      const build = state.builds.find((x) => x.id === m![1]);
      if (!build) return error(404, "NOT_FOUND");
      const reason = String(body().reason ?? "");
      if (!state.policy.effective.allow_waiver) return error(403, "PERMISSION_DENIED");
      if (build.status !== "rejected" || build.scan_status !== "blocked") {
        return error(409, "INVALID_STATE");
      }
      Object.assign(build, {
        status: "succeeded",
        error_code: "",
        scan_status: "waived",
        scan_waiver: { by: "usr_admin", reason, at: NOW },
        verification_status: "skipped",
        image_tag: "r1-rt-1.4.0-amd64",
        updated_at: "2026-10-23T09:00:00Z",
      });
      return json(200, build);
    }
    if ((m = /^GET \/custom-images\/([^/:]+)\/revisions$/.exec(key))) {
      return json(200, { items: state.revisions[m[1]!] ?? [] });
    }
    if ((m = /^GET \/custom-images\/([^/:]+)\/builds$/.exec(key))) {
      return json(200, { items: state.builds.filter((x) => x.custom_image_id === m![1]) });
    }
    if ((m = /^(GET|DELETE) \/custom-images\/([^/:]+)$/.exec(key))) {
      const img = state.images.find((x) => x.id === m![2]);
      if (!img) return error(404, "NOT_FOUND");
      if (m[1] === "DELETE") {
        state.images = state.images.filter((x) => x !== img);
        return route.fulfill({ status: 204 });
      }
      return json(200, img);
    }
    if ((m = /^GET \/custom-image-builds\/([^/:]+)\/logs$/.exec(key))) {
      const build = state.builds.find((x) => x.id === m![1]);
      if (!build) return error(404, "NOT_FOUND");
      if (url.searchParams.get("follow") !== "true") {
        // 还没有日志：页面改用 SSE 实时跟随。
        return json(200, {
          items: [],
          next_seq: -1,
          complete: false,
          truncated: false,
          status: "queued",
        });
      }
      // SSE：回放全部日志，然后构建以 built 结束（产物已推送，等待扫描与验证）。
      Object.assign(build, {
        status: "built",
        image_ref: `${BASE.replace("runtime", "t-acme/java-21")}`,
        added_bytes: 48 * 1024 * 1024,
        build_seconds: 192,
        started_at: NOW,
        finished_at: NOW,
      });
      const events = LOG_LINES.map(
        (text, i) => `id: ${i}\nevent: log\ndata: ${JSON.stringify({ seq: i, text })}\n\n`,
      ).join("");
      return route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: `: connected\n\n${events}event: end\ndata: {"status":"built","truncated":false}\n\n`,
      });
    }
    if ((m = /^GET \/custom-image-builds\/([^/:]+)$/.exec(key))) {
      const build = state.builds.find((x) => x.id === m![1]);
      return build ? json(200, build) : error(404, "NOT_FOUND");
    }
    return error(404, "NOT_FOUND");
  });
  return state;
}
