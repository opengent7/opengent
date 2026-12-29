import type { components } from "@opengent/sdk";
import { describe, expect, it } from "vite-plus/test";

import {
  classAllowsTarget,
  evaluateCreateCompatibility,
  targetSupportsCustomImage,
} from "~/features/instances/compatibility";

type Target = components["schemas"]["Target"];
type InstanceClass = components["schemas"]["InstanceClass"];

function makeTarget(partial: Partial<Target> & { id: string; type: Target["type"] }): Target {
  return {
    name: partial.id,
    status: "ready",
    role: "instances",
    ...partial,
  } as Target;
}

function makeClass(
  partial: Partial<InstanceClass> & { key: string; allowed_target_types: string[] },
): InstanceClass {
  return {
    id: `cls_${partial.key}`,
    name: partial.key,
    cpu_millis: 2000,
    memory_bytes: 4 * 1024 ** 3,
    disk_bytes: 20 * 1024 ** 3,
    sandbox_level: "standard",
    allowed_project_ids: [],
    default: false,
    ...partial,
  } as InstanceClass;
}

const DOCKER_TARGET = makeTarget({ id: "tgt_docker", type: "docker" });
const K8S_TARGET = makeTarget({ id: "tgt_k8s", type: "kubernetes" });
const SSH_TARGET = makeTarget({ id: "tgt_ssh", type: "ssh" });
const SANDBOX_CUSTOM_OK = makeTarget({
  id: "tgt_sb_ok",
  type: "sandbox",
  sandbox: {
    driver: "drv-a",
    hosting: "saas",
    capabilities: { custom_image: true },
    settings: { custom_images: true },
  } as Target["sandbox"],
});
const SANDBOX_CUSTOM_CAP_FALSE = makeTarget({
  id: "tgt_sb_nocap",
  type: "sandbox",
  sandbox: {
    driver: "drv-b",
    hosting: "saas",
    capabilities: { custom_image: false },
    settings: { custom_images: true },
  } as Target["sandbox"],
});
const SANDBOX_CUSTOM_SETTING_OFF = makeTarget({
  id: "tgt_sb_disabled",
  type: "sandbox",
  sandbox: {
    driver: "drv-a",
    hosting: "saas",
    capabilities: { custom_image: true },
    settings: { custom_images: false },
  } as Target["sandbox"],
});
const EXT_SANDBOX_NO_CUSTOM = makeTarget({
  id: "tgt_ext_nocap",
  type: "sandbox",
  extension_sandbox: {
    driver: "ext-drv",
    hosting: "self-hosted",
    capabilities: { custom_image: false },
    settings: { custom_images: true },
  } as Target["extension_sandbox"],
});
const SANDBOX_MISSING_CFG = makeTarget({ id: "tgt_sb_bare", type: "sandbox" });

const DOCKER_ONLY_CLASS = makeClass({
  key: "docker-only",
  allowed_target_types: ["docker"],
  default: true,
});
const MULTI_CLASS = makeClass({
  key: "multi",
  allowed_target_types: ["docker", "sandbox"],
});

describe("instance create compatibility matrix", () => {
  it.each([
    ["docker", DOCKER_TARGET, true],
    ["kubernetes", K8S_TARGET, true],
    ["ssh", SSH_TARGET, true],
    ["sandbox custom_image=true & setting=true", SANDBOX_CUSTOM_OK, true],
    ["sandbox custom_image=false", SANDBOX_CUSTOM_CAP_FALSE, false],
    ["sandbox setting custom_images=false", SANDBOX_CUSTOM_SETTING_OFF, false],
    ["extension_sandbox custom_image=false", EXT_SANDBOX_NO_CUSTOM, false],
    ["sandbox missing config", SANDBOX_MISSING_CFG, false],
  ])("evaluates custom image support for %s", (_label, target, expected) => {
    expect(targetSupportsCustomImage(target)).toBe(expected);
  });

  it("evaluates class allowed_target_types accurately", () => {
    expect(classAllowsTarget(DOCKER_ONLY_CLASS, DOCKER_TARGET)).toBe(true);
    expect(classAllowsTarget(DOCKER_ONLY_CLASS, SANDBOX_CUSTOM_OK)).toBe(false);
    expect(classAllowsTarget(MULTI_CLASS, SANDBOX_CUSTOM_OK)).toBe(true);
  });

  it("blocks custom image + unsupported sandbox target in both selection orders", () => {
    const customFirst = evaluateCreateCompatibility({
      selectedClass: MULTI_CLASS,
      defaultClass: DOCKER_ONLY_CLASS,
      selectedTarget: SANDBOX_CUSTOM_CAP_FALSE,
      imageChoice: "cim_1",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: false,
    });
    expect(customFirst.compatible).toBe(false);
    expect(customFirst.incompatibilities).toEqual(["target_custom_image_unsupported"]);
    expect(customFirst.targetSupportsImage(SANDBOX_CUSTOM_CAP_FALSE)).toBe(false);
    expect(customFirst.targetSupportsImage(SANDBOX_CUSTOM_OK)).toBe(true);
    expect(customFirst.imageChoiceAllowedByTarget("cim_1")).toBe(false);
    expect(customFirst.imageChoiceAllowedByTarget("__standard__")).toBe(true);
    expect(customFirst.imageChoiceAllowedByTarget("__default__")).toBe(true);
  });

  it("blocks default image selection when the effective project/tenant default is a custom image", () => {
    const defaultCustom = evaluateCreateCompatibility({
      selectedClass: MULTI_CLASS,
      defaultClass: MULTI_CLASS,
      selectedTarget: SANDBOX_CUSTOM_CAP_FALSE,
      imageChoice: "__default__",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: true,
    });
    expect(defaultCustom.usesCustomImage).toBe(true);
    expect(defaultCustom.compatible).toBe(false);
    expect(defaultCustom.incompatibilities).toEqual(["target_custom_image_unsupported"]);
    expect(defaultCustom.targetSupportsImage(SANDBOX_CUSTOM_CAP_FALSE)).toBe(false);
    expect(defaultCustom.targetSupportsImage(SANDBOX_CUSTOM_OK)).toBe(true);
    expect(defaultCustom.imageChoiceAllowedByTarget("__default__")).toBe(false);
    expect(defaultCustom.imageChoiceAllowedByTarget("__standard__")).toBe(true);
  });

  it("blocks docker-only class (explicit or tenant default) with sandbox target and flags defaultClassAllowedByTarget", () => {
    const explicitDocker = evaluateCreateCompatibility({
      selectedClass: DOCKER_ONLY_CLASS,
      defaultClass: MULTI_CLASS,
      selectedTarget: SANDBOX_CUSTOM_OK,
      imageChoice: "__default__",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: false,
    });
    expect(explicitDocker.compatible).toBe(false);
    expect(explicitDocker.incompatibilities).toEqual(["class_target_type_mismatch"]);
    expect(explicitDocker.classAllowedByTarget(DOCKER_ONLY_CLASS)).toBe(false);
    expect(explicitDocker.classAllowedByTarget(MULTI_CLASS)).toBe(true);
    expect(explicitDocker.targetAllowedByClass(SANDBOX_CUSTOM_OK)).toBe(false);
    expect(explicitDocker.targetAllowedByClass(DOCKER_TARGET)).toBe(true);

    const defaultDocker = evaluateCreateCompatibility({
      selectedClass: MULTI_CLASS,
      defaultClass: DOCKER_ONLY_CLASS,
      selectedTarget: SANDBOX_CUSTOM_OK,
      imageChoice: "__default__",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: false,
    });
    expect(defaultDocker.compatible).toBe(true);
    expect(defaultDocker.defaultClassAllowedByTarget).toBe(false);

    const usingDefaultDocker = evaluateCreateCompatibility({
      selectedClass: undefined,
      defaultClass: DOCKER_ONLY_CLASS,
      selectedTarget: SANDBOX_CUSTOM_OK,
      imageChoice: "__default__",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: false,
    });
    expect(usingDefaultDocker.compatible).toBe(false);
    expect(usingDefaultDocker.incompatibilities).toEqual(["class_target_type_mismatch"]);
    expect(usingDefaultDocker.defaultClassAllowedByTarget).toBe(false);
  });

  it("reports both incompatibilities simultaneously when class and custom image both conflict", () => {
    const result = evaluateCreateCompatibility({
      selectedClass: DOCKER_ONLY_CLASS,
      defaultClass: DOCKER_ONLY_CLASS,
      selectedTarget: SANDBOX_CUSTOM_SETTING_OFF,
      imageChoice: "cim_1",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: false,
    });
    expect(result.compatible).toBe(false);
    expect(result.incompatibilities).toEqual([
      "target_custom_image_unsupported",
      "class_target_type_mismatch",
    ]);
  });

  it("allows standard image and auto-scheduled target without incompatibilities", () => {
    const result = evaluateCreateCompatibility({
      selectedClass: MULTI_CLASS,
      defaultClass: DOCKER_ONLY_CLASS,
      selectedTarget: SANDBOX_CUSTOM_CAP_FALSE,
      imageChoice: "__standard__",
      defaultValue: "__default__",
      standardValue: "__standard__",
      defaultImageIsCustom: true,
    });
    expect(result.compatible).toBe(true);
    expect(result.incompatibilities).toEqual([]);
  });
});
