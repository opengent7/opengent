import type { components } from "@opengent/sdk";

type Target = components["schemas"]["Target"];
type InstanceClass = components["schemas"]["InstanceClass"];
type SandboxTargetConfig = components["schemas"]["SandboxTargetConfig"];

export type CreateIncompatibility =
  | "target_custom_image_unsupported"
  | "class_target_type_mismatch";

export function targetSandboxConfig(target: Target): SandboxTargetConfig | undefined {
  return target.sandbox ?? target.extension_sandbox;
}

export function targetSupportsCustomImage(target: Target): boolean {
  if (target.type === "sandbox") {
    const sb = targetSandboxConfig(target);
    if (!sb) return false;
    if (sb.settings?.custom_images === false) return false;
    return sb.capabilities?.custom_image === true;
  }
  return target.type === "docker" || target.type === "kubernetes" || target.type === "ssh";
}

export function classAllowsTarget(cls: InstanceClass, target: Target): boolean {
  if (!cls.allowed_target_types || cls.allowed_target_types.length === 0) return true;
  return cls.allowed_target_types.includes(target.type);
}

export function isEffectiveCustomImageChoice(
  imageChoice: string,
  defaultValue: string,
  standardValue: string,
  defaultImageIsCustom: boolean,
): boolean {
  if (imageChoice === standardValue) return false;
  if (imageChoice === defaultValue) return defaultImageIsCustom;
  return true;
}

export type CreateCompatibility = {
  usesCustomImage: boolean;
  effectiveClass: InstanceClass | undefined;
  defaultClassAllowedByTarget: boolean;
  incompatibilities: readonly CreateIncompatibility[];
  compatible: boolean;
  targetSupportsImage: (target: Target) => boolean;
  targetAllowedByClass: (target: Target) => boolean;
  classAllowedByTarget: (cls: InstanceClass) => boolean;
  imageChoiceAllowedByTarget: (choice: string) => boolean;
};

export function evaluateCreateCompatibility(input: {
  selectedClass: InstanceClass | undefined;
  defaultClass: InstanceClass | undefined;
  selectedTarget: Target | undefined;
  imageChoice: string;
  defaultValue: string;
  standardValue: string;
  defaultImageIsCustom: boolean;
}): CreateCompatibility {
  const {
    selectedClass,
    defaultClass,
    selectedTarget,
    imageChoice,
    defaultValue,
    standardValue,
    defaultImageIsCustom,
  } = input;
  const usesCustomImage = isEffectiveCustomImageChoice(
    imageChoice,
    defaultValue,
    standardValue,
    defaultImageIsCustom,
  );
  const effectiveClass = selectedClass ?? defaultClass;
  const defaultClassAllowedByTarget =
    !selectedTarget || !defaultClass || classAllowsTarget(defaultClass, selectedTarget);
  const incompatibilities: CreateIncompatibility[] = [];

  if (selectedTarget && usesCustomImage && !targetSupportsCustomImage(selectedTarget)) {
    incompatibilities.push("target_custom_image_unsupported");
  }
  if (selectedTarget && effectiveClass && !classAllowsTarget(effectiveClass, selectedTarget)) {
    incompatibilities.push("class_target_type_mismatch");
  }

  return {
    usesCustomImage,
    effectiveClass,
    defaultClassAllowedByTarget,
    incompatibilities,
    compatible: incompatibilities.length === 0,
    targetSupportsImage: (target) => !usesCustomImage || targetSupportsCustomImage(target),
    targetAllowedByClass: (target) => !effectiveClass || classAllowsTarget(effectiveClass, target),
    classAllowedByTarget: (cls) => !selectedTarget || classAllowsTarget(cls, selectedTarget),
    imageChoiceAllowedByTarget: (choice) =>
      !selectedTarget ||
      !isEffectiveCustomImageChoice(choice, defaultValue, standardValue, defaultImageIsCustom) ||
      targetSupportsCustomImage(selectedTarget),
  };
}
