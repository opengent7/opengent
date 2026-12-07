import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import {
  type RouteTable,
  emptyArrays,
  emptyObjects,
  fill,
  itemOf,
  listProps,
  makeIdGen,
  makeRuntime,
  mountRoutes,
  okItem,
  pick,
  removeById,
  singletonProp,
  strFields,
  table,
} from "./mockRoute";

type S = components["schemas"];
type Image = S["CustomImage"];
type Revision = S["CustomImageRevision"];
type Build = S["CustomImageBuild"];
type Spec = S["CustomImageSpec"];
type PolicyView = S["TenantImagePolicyView"];
type BuildSettings = S["ImageBuildSettings"];

export type ImageMockState = {
  images: Image[];
  revisions: Record<string, Revision[]>;
  builds: Build[];
  writes: { key: string; body: Record<string, unknown> }[];
  buildError?: { status: number; code: string };
  findings: Record<string, S["CustomImageVulnerability"][]>;
  policy: PolicyView;
  buildSettings: BuildSettings;
  projectDefaults: Record<string, string | undefined>;
  memberImageChoice: Record<string, boolean>;
  standardImageChoice: Record<string, boolean>;
  tenantDefault?: string;
};

const NOW = "2026-10-23T08:00:00Z";
const META = { created_by: "usr_1", created_at: NOW, updated_at: NOW } as const;
const BASE = "registry.example.com/opengent/runtime@sha256:7f48";
const FLOOR = { block_severity: "CRITICAL", block_unfixed: false, allow_waiver: true } as const;
const SWITCH_FLOOR = {
  verification_min_mode: "first_build_per_revision",
  allow_blocked_runtime_stay: false,
  blocked_runtime_max_grace_hours: 24,
} as const;
const SWITCH_DEFAULTS = {
  verification_mode: "first_build_per_revision",
  blocked_runtime_action: "fallback",
  blocked_runtime_grace_hours: 24,
} as const;

export const LOG_LINES = [
  "[prepare] pulling base image\n",
  "#5 [2/3] RUN apt-get update && apt-get install -y 'postgresql-client'\n",
  "[publish] pushed staging tag\n",
];

function render(spec: Spec): string {
  const lines = ["FROM base", "USER root"];
  if (spec.apt?.length)
    lines.push(
      `RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ${spec.apt.map((p) => `'${p}'`).join(" ")} && rm -rf /var/lib/apt/lists/*`,
    );
  for (const cmd of spec.run ?? [])
    lines.push(`RUN ["/bin/bash", "-eo", "pipefail", "-c", ${JSON.stringify(cmd)}]`);
  return `${[...lines, "# OpenGent platform seal (not editable).", "USER root", 'ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]'].join("\n")}\n`;
}

const makeImage = (over: Partial<Image> & Pick<Image, "id" | "key" | "name">): Image => ({
  description: "",
  scope: "tenant",
  status: "active",
  latest_revision: 1,
  pending_revisions: 0,
  auto_rebuild: true,
  allowed_project_ids: [],
  verification: {},
  ...META,
  ...over,
});

const makeRevision = (custom_image_id: string, spec: Spec, spec_hash: string): Revision => ({
  custom_image_id,
  revision: 1,
  spec,
  spec_hash,
  dockerfile: render(spec),
  approval_status: "not_required",
  reject_reason: "",
  created_by: "usr_1",
  created_at: NOW,
});

const makeBuild = (over: Partial<Build> & Pick<Build, "id" | "custom_image_id">): Build => ({
  revision: 1,
  runtime_version_id: "rtv_1",
  base_image_ref: BASE,
  platform: "linux/amd64",
  trigger: "manual",
  status: "queued",
  ...fill("", "error_code error image_ref"),
  ...fill(0, "added_bytes log_bytes"),
  ...fill("pending" as const, "scan_status verification_status"),
  scan_summary: {},
  stripped_files: [],
  log_truncated: false,
  ...META,
  ...over,
});

const sev = (CRITICAL: number, HIGH: number, MEDIUM: number, LOW: number) => ({
  CRITICAL,
  HIGH,
  MEDIUM,
  LOW,
  UNKNOWN: 0,
});

export function seedBlockedImage(state: ImageMockState): { image: Image; build: Build } {
  const spec: Spec = { version: 1, npm: ["lodash@4.17.11"] };
  const image = makeImage({ id: "cim_seed", key: "web-tools", name: "Web tools" });
  const build = makeBuild({
    id: "cib_seed",
    custom_image_id: image.id,
    trigger: "revision",
    status: "rejected",
    error_code: "IMAGE_SCAN_BLOCKED",
    image_ref: BASE.replace("runtime", "t-acme/web-tools"),
    added_bytes: 12 * 1024 * 1024,
    scan_status: "blocked",
    scan_summary: {
      added: sev(1, 0, 0, 0),
      base: sev(0, 2, 5, 9),
      blocking: 1,
      policy: FLOOR,
      db_updated_at: "2026-10-23T07:12:39Z",
      db_stale: false,
      java_db: true,
    },
    scan_db_version: "2026-10-23T07:12:39Z",
    scanned_at: NOW,
    stripped_files: ["/usr/bin/newgrp"],
    build_seconds: 140,
    started_at: NOW,
    finished_at: NOW,
  });
  state.images.push(image);
  state.revisions[image.id] = [makeRevision(image.id, spec, "9f1c")];
  state.builds.unshift(build);
  state.findings[build.id] = table<S["CustomImageVulnerability"]>(
    "id pkg installed fixed severity status layer target type title",
    [
      "CVE-2019-10744|lodash|4.17.11|4.17.12|CRITICAL|fixed|added|Node.js|node-pkg|nodejs-lodash: prototype pollution in defaultsDeep function",
      "CVE-2023-4911|libc6|2.36-9||HIGH|affected|base|debian 12|debian|glibc: buffer overflow in ld.so",
    ],
  );
  return { image, build };
}

export async function mockCustomImages(page: Page): Promise<ImageMockState> {
  const state: ImageMockState = {
    ...emptyArrays("images builds writes"),
    ...emptyObjects("revisions findings projectDefaults memberImageChoice standardImageChoice"),
    policy: {
      ...fill(true, "require_project_approval allow_scan_waiver build_before_approval"),
      ...fill(false, "scan_block_unfixed require_tenant_image_verification"),
      scan_block_severity: "CRITICAL",
      effective: FLOOR,
      platform_floor: FLOOR,
      secret_scan_scope: "files_env_run",
      upgrade_when_image_not_ready: "error",
      revision_rollout: "on_next_start",
      ...SWITCH_DEFAULTS,
      effective_switches: { ...SWITCH_DEFAULTS },
      switch_floor: { ...SWITCH_FLOOR },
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
      ...fill(false, "scan_block_unfixed audit_registry_tokens notify_existing_k8s_warnings"),
      ...SWITCH_FLOOR,
      super_admin_tenant_image_access: "full",
      node_image_gc: {
        min_idle_minutes: 60,
        max_idle_hours: 168,
        max_cache_gib: 20,
        rootfs_unreferenced_hours: 24,
      },
    },
  };
  const id = makeIdGen();
  const onImg = itemOf(() => state.images);
  const onBuild = itemOf(() => state.builds);
  const selectable = (project: string): S["ProjectImage"][] =>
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
        ...pick(img, "id key name description scope"),
        published_revision: img.published_revision!,
      }));

  const preRoutes: RouteTable = {
    "GET /runtimes": (c) =>
      c.list([
        makeRuntime({
          id: "rtv_1",
          version: "rt-1.4.0",
          image: BASE,
          runtime_agent_version: "0.1.0",
          min_client_version: "",
          status: "published",
          is_default: true,
          created_at: NOW,
        }),
      ]),
    "(GET|PUT) /tenants/{id}/image-policy": (c) => {
      if (c.method === "PUT") {
        const b = c.body<S["TenantImagePolicy"]>();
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
      return c.ok(state.policy);
    },
    ...singletonProp("/platform/image-build-settings", "PUT", state, "buildSettings"),
    "GET /projects/{id}/images": (c) => {
      const project = c.params[0]!;
      const items = selectable(project);
      const [pd, td] = [state.projectDefaults[project], state.tenantDefault];
      const usable = (v?: string) => v !== undefined && items.some((x) => x.id === v);
      return c.ok({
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
    },
    "PATCH /projects/{id}": (c) => {
      const project = c.params[0]!;
      const b = c.body();
      if ("default_custom_image_id" in b) {
        const imgId = b.default_custom_image_id as string | null;
        if (imgId && !selectable(project).some((x) => x.id === imgId))
          return c.err(
            400,
            "INVALID_ARGUMENT",
            { field: "default_custom_image_id", reason: "not_published" },
            "not selectable",
          );
        state.projectDefaults[project] = imgId ?? undefined;
      }
      if (typeof b.member_image_choice === "boolean")
        state.memberImageChoice[project] = b.member_image_choice;
      if (typeof b.standard_image_choice === "boolean")
        state.standardImageChoice[project] = b.standard_image_choice;
      return c.route.fallback();
    },
    "PATCH /tenants/{id}": (c) => {
      const b = c.body();
      if ("default_custom_image_id" in b)
        state.tenantDefault = (b.default_custom_image_id as string | null) ?? undefined;
      return c.route.fallback();
    },
    "GET /platform/image-builds": (c) => {
      const statuses = c.qAll("status");
      const items: S["PlatformImageBuild"][] = state.builds.map((b) => {
        const img = state.images.find((x) => x.id === b.custom_image_id);
        return {
          ...pick(
            b,
            "id custom_image_id revision runtime_version_id platform trigger status error_code scan_status verification_status added_bytes created_at updated_at",
          ),
          tenant_id: "tnt_acme",
          tenant_slug: "acme",
          tenant_name: "Acme",
          custom_image_key: img?.key ?? "",
          custom_image_name: img?.name ?? "",
          runtime_version: "rt-1.4.0",
          build_seconds: b.build_seconds ?? 0,
        };
      });
      return c.list(statuses.length ? items.filter((x) => statuses.includes(x.status)) : items);
    },
  };

  const imageRoutes: RouteTable = {
    ...listProps(state, "/custom-images:images"),
    "POST /custom-images:render": (c) =>
      c.ok({
        valid: true,
        violations: [],
        dockerfile: render(c.body().spec as Spec),
        profile_script: "",
        spec_hash: "5b0c6f1d2a6a4e3b9c8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a2b1c0d9e8f7a6b",
      }),
    "POST /custom-images": (c) => {
      const b = c.body();
      const img = makeImage({
        id: id("cim"),
        ...strFields(b, "key name description"),
        scope: b.project_id ? "project" : "tenant",
        ...(b.project_id ? { project_id: String(b.project_id) } : {}),
        auto_rebuild: b.auto_rebuild !== false,
        allowed_project_ids: (b.allowed_project_ids as string[]) ?? [],
      });
      state.images.push(img);
      state.revisions[img.id] = [makeRevision(img.id, b.spec as Spec, "5b0c6f1d")];
      return c.created(img);
    },
    "POST /custom-images/{id}:build": onImg((img, c) => {
      const b = c.body();
      if (state.buildError) return c.err(state.buildError.status, state.buildError.code);
      const build = makeBuild({
        id: id("cib"),
        custom_image_id: img.id,
        revision: typeof b.revision === "number" ? b.revision : img.latest_revision,
      });
      state.builds.unshift(build);
      return c.accepted(build);
    }),
    "POST /custom-images/{id}:publish": onImg((img, c) => {
      const revision = Number(c.body().revision);
      const builds = state.builds.filter(
        (x) => x.custom_image_id === img.id && x.revision === revision,
      );
      if (!builds.some((x) => x.status === "succeeded")) {
        const latest = builds[0];
        return latest?.status === "rejected" && latest.error_code === "IMAGE_SCAN_BLOCKED"
          ? c.err(409, "IMAGE_SCAN_BLOCKED", { revision, build_id: latest.id }, "blocked")
          : c.err(
              409,
              "IMAGE_NOT_READY",
              { revision, build_status: latest?.status ?? "" },
              "not ready",
            );
      }
      return c.ok(
        Object.assign(img, { published_revision: revision, status: "active", updated_at: NOW }),
      );
    }),
    "POST /custom-images/{id}:deprecate": onImg((img, c) => {
      if (img.status === "deprecated") return c.err(409, "INVALID_STATE");
      img.status = "deprecated";
      return c.ok(img);
    }),
    "GET /custom-image-builds/{id}/scan": onBuild((build, c) => {
      const items = state.findings[build.id] ?? [];
      return c.ok({
        build_id: build.id,
        ...pick(build, "scan_status scanned_at"),
        scan_db_version: build.scan_db_version ?? "",
        summary: build.scan_summary,
        ...(build.scan_waiver ? { waiver: build.scan_waiver } : {}),
        total: items.length,
        truncated: false,
        vulnerabilities: items,
      });
    }),
    "POST /custom-image-builds/{id}:waive-scan": onBuild((build, c) => {
      const reason = String(c.body().reason ?? "");
      if (!state.policy.effective.allow_waiver) return c.err(403, "PERMISSION_DENIED");
      if (build.status !== "rejected" || build.scan_status !== "blocked")
        return c.err(409, "INVALID_STATE");
      return c.ok(
        Object.assign(build, {
          status: "succeeded",
          error_code: "",
          scan_status: "waived",
          scan_waiver: { by: "usr_admin", reason, at: NOW },
          verification_status: "skipped",
          image_tag: "r1-rt-1.4.0-amd64",
          updated_at: "2026-10-23T09:00:00Z",
        }),
      );
    }),
    "GET /custom-images/{id}/revisions": (c) => c.list(state.revisions[c.params[0]!] ?? []),
    "GET /custom-images/{id}/builds": (c) =>
      c.list(state.builds.filter((x) => x.custom_image_id === c.params[0])),
    "GET /custom-images/{id}": onImg(okItem),
    "DELETE /custom-images/{id}": removeById(state, "images", true),
    "GET /custom-image-builds/{id}/logs": onBuild((build, c) => {
      if (c.q("follow") !== "true")
        return c.ok({
          items: [],
          next_seq: -1,
          ...fill(false, "complete truncated"),
          status: "queued",
        });
      Object.assign(build, {
        status: "built",
        image_ref: BASE.replace("runtime", "t-acme/java-21"),
        added_bytes: 48 * 1024 * 1024,
        build_seconds: 192,
        started_at: NOW,
        finished_at: NOW,
      });
      const events = LOG_LINES.map(
        (text, i) => `id: ${i}\nevent: log\ndata: ${JSON.stringify({ seq: i, text })}\n\n`,
      ).join("");
      return c.route.fulfill({
        status: 200,
        contentType: "text/event-stream",
        body: `: connected\n\n${events}event: end\ndata: {"status":"built","truncated":false}\n\n`,
      });
    }),
    "GET /custom-image-builds/{id}": onBuild(okItem),
  };

  await mountRoutes(
    page,
    [
      preRoutes,
      (c) => (!c.path.startsWith("/custom-image") ? c.route.fallback() : false),
      imageRoutes,
    ],
    { writes: state.writes },
  );
  return state;
}
