import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

type Image = components["schemas"]["CustomImage"];
type Revision = components["schemas"]["CustomImageRevision"];
type Build = components["schemas"]["CustomImageBuild"];
type Spec = components["schemas"]["CustomImageSpec"];

/**
 * 自定义镜像接口的模拟（叠加在 mockApi 之上，后注册的路由先匹配，未处理的请求交回 mockApi）。渲染与服务端的
 * domain.RenderCustomImage 形状一致但只覆盖用例用到的部分；构建排队后日志经 SSE 回放并以 built 结束。
 */
export type ImageMockState = {
  images: Image[];
  revisions: Record<string, Revision[]>;
  builds: Build[];
  writes: { key: string; body: Record<string, unknown> }[];
  /** :build 返回的错误（例如构建服务未开启），清除前一直返回（SDK 会对 503 重试）。 */
  buildError?: { status: number; code: string };
};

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
  const state: ImageMockState = { images: [], revisions: {}, builds: [], writes: [] };
  let seq = 0;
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
