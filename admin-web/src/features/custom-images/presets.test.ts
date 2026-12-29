import { describe, expect, it } from "vite-plus/test";

import {
  clampTemplateName,
  clonePresetSpec,
  findTemplatePreset,
  resolveStarterPresetId,
  specFormEquals,
  STARTER_TEMPLATE_PRESETS,
  suggestCloneKey,
  TEMPLATE_PRESETS,
} from "~/features/custom-images/presets";
import {
  EMPTY_SPEC_FORM,
  imageMetadataShape,
  KEY_RE,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";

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

  it("generates valid non-colliding KEY_RE clone keys and Unicode-safe clamped names for all edge cases", () => {
    const cases = [
      "python-uv",
      "python-uv-copy",
      "python-uv-copy-2",
      "python-uv-copy-9",
      "A".repeat(80),
      "a".repeat(63),
      `${"a".repeat(58)}-copy`,
      `${"a".repeat(56)}-copy-2`,
      `${"a".repeat(56)}-copy-9`,
      `${"a".repeat(51)}-copy-999999`,
      `a-copy-${"9".repeat(56)}`,
      `${"a".repeat(56)}--copy`,
      "copy",
      "template-copy",
      "---weird___KEY!!---",
      "",
      "x",
      `${"a".repeat(57)}--b`,
      `${"a-".repeat(31)}a`,
    ];
    for (const raw of cases) {
      const key = suggestCloneKey(raw);
      expect(KEY_RE.test(key), `invalid clone key ${key} from ${raw}`).toBe(true);
      expect(key.length).toBeLessThanOrEqual(63);
      expect(key).not.toBe(raw.trim().toLowerCase());
    }
    expect(suggestCloneKey("python-uv")).toBe("python-uv-copy");
    expect(suggestCloneKey("python-uv-copy")).toBe("python-uv-copy-2");
    expect(suggestCloneKey("python-uv-copy-2")).toBe("python-uv-copy-3");
    expect(suggestCloneKey(`${"a".repeat(58)}-copy`)).toBe(`${"a".repeat(56)}-copy-2`);
    expect(suggestCloneKey(`${"a".repeat(56)}-copy-9`)).toBe(`${"a".repeat(55)}-copy-10`);
    expect(suggestCloneKey("")).toBe("template-copy");

    const nameSchema = imageMetadataShape().name;
    const nameCases = [
      `  ${"x".repeat(120)}  `,
      `${"a".repeat(99)}😀`,
      "😀".repeat(60),
      `${"中文模板".repeat(30)}🚀`,
    ];
    for (const raw of nameCases) {
      const clamped = clampTemplateName(raw);
      expect(() => encodeURIComponent(clamped), `broken surrogate pair for ${raw}`).not.toThrow();
      expect(clamped.length).toBeLessThanOrEqual(100);
      expect(Array.from(clamped).length).toBeLessThanOrEqual(100);
      expect(nameSchema.safeParse(clamped).success).toBe(true);
    }
    expect(clampTemplateName(`${"a".repeat(99)}😀`)).toBe("a".repeat(99));
  });
});
