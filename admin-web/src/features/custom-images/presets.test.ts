import { describe, expect, it } from "vite-plus/test";

import {
  clonePresetSpec,
  findTemplatePreset,
  resolveStarterPresetId,
  specFormEquals,
  STARTER_TEMPLATE_PRESETS,
  TEMPLATE_PRESETS,
} from "~/features/custom-images/presets";
import { EMPTY_SPEC_FORM, KEY_RE, specFormSchema, toSpec } from "~/features/custom-images/schema";

describe("template starter presets", () => {
  it("validates every built-in preset against KEY_RE and specFormSchema", () => {
    const ids = new Set<string>();
    for (const preset of TEMPLATE_PRESETS) {
      expect(ids.has(preset.id)).toBe(false);
      ids.add(preset.id);
      expect(KEY_RE.test(preset.defaultKey), `invalid defaultKey ${preset.defaultKey}`).toBe(true);
      const parsed = specFormSchema().safeParse(preset.spec);
      expect(parsed.success, `invalid spec for preset ${preset.id}`).toBe(true);
      const spec = toSpec(preset.spec);
      expect(spec.version === 1 || spec.version === 2).toBe(true);
    }
    expect(STARTER_TEMPLATE_PRESETS.every((p) => p.kind === "starter")).toBe(true);
    expect(STARTER_TEMPLATE_PRESETS.some((p) => p.id === "standard")).toBe(false);
  });

  it("deep-clones preset specs so edits do not mutate the catalog", () => {
    const preset = findTemplatePreset("claude-focused");
    expect(preset).toBeDefined();
    const cloned = clonePresetSpec(preset!);
    cloned.providers.push("codex");
    expect(preset!.spec.providers).toEqual(["claude-code"]);
  });

  it("normalizes non-starter and unknown preset ids to blank", () => {
    expect(resolveStarterPresetId("python-uv")).toBe("python-uv");
    expect(resolveStarterPresetId("standard")).toBe("blank");
    expect(resolveStarterPresetId("does-not-exist")).toBe("blank");
    expect(resolveStarterPresetId(undefined)).toBe("blank");
  });

  it("detects canonical spec edits accurately across complete and partially filled recipe fields", () => {
    const python = clonePresetSpec(findTemplatePreset("python-uv")!);
    expect(specFormEquals(python, findTemplatePreset("python-uv")!.spec)).toBe(true);
    expect(specFormEquals({ ...python, apt: "  python3-venv \n" }, python)).toBe(true);
    expect(specFormEquals({ ...python, apt: "python3-venv\ncurl" }, python)).toBe(false);
    expect(specFormEquals({ ...python, env: [{ name: "FOO", value: "bar" }] }, python)).toBe(false);
    expect(
      specFormEquals({ ...EMPTY_SPEC_FORM, env: [{ name: "", value: "manual" }] }, EMPTY_SPEC_FORM),
    ).toBe(false);
    expect(
      specFormEquals({ ...EMPTY_SPEC_FORM, env: [{ name: "FOO", value: "" }] }, EMPTY_SPEC_FORM),
    ).toBe(false);
    expect(
      specFormEquals({ ...EMPTY_SPEC_FORM, env: [{ name: "", value: "" }] }, EMPTY_SPEC_FORM),
    ).toBe(true);
    expect(
      specFormEquals(
        { ...EMPTY_SPEC_FORM, files: [{ path: "", mode: "0644", content: "draft" }] },
        EMPTY_SPEC_FORM,
      ),
    ).toBe(false);
    expect(
      specFormEquals(
        { ...EMPTY_SPEC_FORM, files: [{ path: "/etc/custom", mode: "0644", content: "" }] },
        EMPTY_SPEC_FORM,
      ),
    ).toBe(false);
    expect(
      specFormEquals(
        { ...EMPTY_SPEC_FORM, files: [{ path: "", mode: "0644", content: "" }] },
        EMPTY_SPEC_FORM,
      ),
    ).toBe(true);
    expect(specFormEquals({ ...python, run: [{ command: "echo hi" }] }, python)).toBe(false);
    expect(specFormEquals(EMPTY_SPEC_FORM, python)).toBe(false);
    expect(findTemplatePreset("minimal-base")?.highlights).toEqual([]);
  });
});
