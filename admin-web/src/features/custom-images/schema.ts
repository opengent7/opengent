import { z } from "zod";

import type { CustomImageSpec } from "~/features/custom-images/api";
import { i18n } from "~/i18n";

export const LIMITS = {
  apt: 100,
  npm: 50,
  pip: 50,
  env: 50,
  envValueBytes: 4 << 10,
  pathPrepend: 20,
  files: 100,
  filesBytes: 1 << 20,
  run: 30,
  runBytes: 4 << 10,
} as const;

export const KEY_RE = /^[a-z0-9][a-z0-9-]{0,62}$/;
export const APT_RE = /^[a-z0-9][a-z0-9+.-]*(=[A-Za-z0-9.+~:-]+)?$/;
export const NPM_RE =
  /^(@[a-z0-9][a-z0-9._-]*\/)?[a-z0-9][a-z0-9._-]*@[A-Za-z0-9][A-Za-z0-9.+_-]*$/;
export const PIP_RE =
  /^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?(\[[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*\])?(==[A-Za-z0-9.+!_-]+)?$/;
export const ENV_NAME_RE = /^[A-Z_][A-Z0-9_]{0,63}$/;
export const IMAGE_PATH_RE = /^(\/[A-Za-z0-9._@+=,-]+)+$/;
export const FILE_MODE_RE = /^0?[0-7]{3}$/;

export const SELECTABLE_RUNTIME_PROVIDERS = [
  "claude-code",
  "codex",
  "opencode",
  "pi",
  "antigravity",
] as const;

export type SelectableRuntimeProvider = (typeof SELECTABLE_RUNTIME_PROVIDERS)[number];

export type ProvidersMode = "default" | "custom";

export type SpecFormValues = {
  baseVersion: 1 | 2;
  providersMode: ProvidersMode;
  providers: SelectableRuntimeProvider[];
  apt: string;
  npm: string;
  pip: string;
  pathPrepend: string;
  env: { name: string; value: string }[];
  files: { path: string; mode: string; content: string }[];
  run: { command: string }[];
};

export const EMPTY_SPEC_FORM: SpecFormValues = {
  baseVersion: 1,
  providersMode: "default",
  providers: [],
  apt: "",
  npm: "",
  pip: "",
  pathPrepend: "",
  env: [],
  files: [],
  run: [],
};

export function lines(text: string): string[] {
  return text
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l !== "");
}

const bytes = (s: string) => new TextEncoder().encode(s).length;
const msg = (key: string, values: Record<string, unknown> = {}): string =>
  String(i18n.t(`customImages:validation.${key}` as never, values));

function checkList(
  ctx: z.RefinementCtx,
  path: keyof SpecFormValues,
  text: string,
  re: RegExp,
  max: number,
) {
  const items = lines(text);
  const bad = items.filter((x) => !re.test(x));
  if (bad.length > 0) {
    ctx.addIssue({ code: "custom", path: [path], message: msg(path, { items: bad.join(", ") }) });
  } else if (items.length > max) {
    ctx.addIssue({ code: "custom", path: [path], message: msg("tooMany", { max }) });
  }
}

export function imageMetadataShape() {
  return {
    name: z.string().trim().min(1, msg("name")).max(100, msg("name")),
    description: z.string().trim().max(500, msg("description")),
    auto_rebuild: z.boolean(),
    allowed_project_ids: z.array(z.string()),
  };
}

export function specFormSchema() {
  return z
    .object({
      baseVersion: z.union([z.literal(1), z.literal(2)]),
      providersMode: z.enum(["default", "custom"]),
      providers: z.array(z.enum(SELECTABLE_RUNTIME_PROVIDERS)),
      apt: z.string(),
      npm: z.string(),
      pip: z.string(),
      pathPrepend: z.string(),
      env: z.array(z.object({ name: z.string(), value: z.string() })),
      files: z.array(z.object({ path: z.string(), mode: z.string(), content: z.string() })),
      run: z.array(z.object({ command: z.string() })),
    })
    .superRefine((v, ctx) => {
      checkList(ctx, "apt", v.apt, APT_RE, LIMITS.apt);
      checkList(ctx, "npm", v.npm, NPM_RE, LIMITS.npm);
      checkList(ctx, "pip", v.pip, PIP_RE, LIMITS.pip);
      checkList(ctx, "pathPrepend", v.pathPrepend, IMAGE_PATH_RE, LIMITS.pathPrepend);

      if (v.env.length > LIMITS.env) {
        ctx.addIssue({
          code: "custom",
          path: ["env"],
          message: msg("tooMany", { max: LIMITS.env }),
        });
      }
      const names = new Set<string>();
      v.env.forEach((e, i) => {
        const name = e.name.trim();
        if (!ENV_NAME_RE.test(name)) {
          ctx.addIssue({ code: "custom", path: ["env", i, "name"], message: msg("envName") });
        } else if (names.has(name)) {
          ctx.addIssue({ code: "custom", path: ["env", i, "name"], message: msg("envDuplicate") });
        }
        names.add(name);
        if (bytes(e.value) > LIMITS.envValueBytes) {
          ctx.addIssue({ code: "custom", path: ["env", i, "value"], message: msg("envValue") });
        }
      });

      if (v.files.length > LIMITS.files) {
        ctx.addIssue({
          code: "custom",
          path: ["files"],
          message: msg("tooMany", { max: LIMITS.files }),
        });
      }
      let total = 0;
      v.files.forEach((f, i) => {
        if (!IMAGE_PATH_RE.test(f.path.trim())) {
          ctx.addIssue({ code: "custom", path: ["files", i, "path"], message: msg("filePath") });
        }
        if (f.mode.trim() !== "" && !FILE_MODE_RE.test(f.mode.trim())) {
          ctx.addIssue({ code: "custom", path: ["files", i, "mode"], message: msg("fileMode") });
        }
        total += bytes(f.content);
      });
      if (total > LIMITS.filesBytes) {
        ctx.addIssue({ code: "custom", path: ["files"], message: msg("filesSize") });
      }

      const commands = v.run.filter((r) => r.command.trim() !== "");
      if (commands.length > LIMITS.run) {
        ctx.addIssue({
          code: "custom",
          path: ["run"],
          message: msg("tooMany", { max: LIMITS.run }),
        });
      }
      v.run.forEach((r, i) => {
        if (bytes(r.command) > LIMITS.runBytes) {
          ctx.addIssue({ code: "custom", path: ["run", i, "command"], message: msg("runSize") });
        }
      });
    });
}

export function toSpec(v: SpecFormValues): CustomImageSpec {
  const customProviders = v.providersMode === "custom";
  const spec: CustomImageSpec = customProviders
    ? {
        version: 2,
        providers: [...new Set(v.providers)].toSorted(),
      }
    : { version: v.baseVersion };
  const apt = lines(v.apt);
  const npm = lines(v.npm);
  const pip = lines(v.pip);
  const pathPrepend = lines(v.pathPrepend);
  const env = v.env.filter((e) => e.name.trim() !== "");
  const files = v.files.filter((f) => f.path.trim() !== "" || f.content !== "");
  const run = v.run.map((r) => r.command.trim()).filter((c) => c !== "");
  if (apt.length > 0) spec.apt = apt;
  if (npm.length > 0) spec.npm = npm;
  if (pip.length > 0) spec.pip = pip;
  if (env.length > 0) spec.env = Object.fromEntries(env.map((e) => [e.name.trim(), e.value]));
  if (pathPrepend.length > 0) spec.path_prepend = pathPrepend;
  if (files.length > 0) {
    spec.files = files.map((f) => ({
      path: f.path.trim(),
      content: f.content,
      ...(f.mode.trim() !== "" ? { mode: f.mode.trim() } : {}),
    }));
  }
  if (run.length > 0) spec.run = run;
  return spec;
}

const SELECTABLE_SET = new Set<string>(SELECTABLE_RUNTIME_PROVIDERS);

export function fromSpec(spec: CustomImageSpec | undefined): SpecFormValues {
  if (!spec) return EMPTY_SPEC_FORM;
  const hasCustomProviders = spec.providers !== undefined;
  return {
    baseVersion: spec.version === 2 ? 2 : 1,
    providersMode: hasCustomProviders ? "custom" : "default",
    providers: hasCustomProviders
      ? (spec.providers ?? []).filter((p): p is SelectableRuntimeProvider => SELECTABLE_SET.has(p))
      : [],
    apt: (spec.apt ?? []).join("\n"),
    npm: (spec.npm ?? []).join("\n"),
    pip: (spec.pip ?? []).join("\n"),
    pathPrepend: (spec.path_prepend ?? []).join("\n"),
    env: Object.entries(spec.env ?? {}).map(([name, value]) => ({ name, value })),
    files: (spec.files ?? []).map((f) => ({
      path: f.path,
      mode: f.mode ?? "",
      content: f.content,
    })),
    run: (spec.run ?? []).map((command) => ({ command })),
  };
}
