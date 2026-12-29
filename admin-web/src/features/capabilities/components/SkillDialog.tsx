import type { components } from "@opengent/sdk";

import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";

type Skill = components["schemas"]["Skill"];

export type SkillCreateTab = "url" | "zip" | "market" | "manual";

export type SkillDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Skill | null;
  defaultTab?: SkillCreateTab;
  onClose: () => void;
  onCreated?: (s: Skill) => void;
};

const loadSkillDialogBody = () =>
  import("~/features/capabilities/components/SkillDialogBody").then((m) => ({
    default: m.SkillDialogBody,
  }));

export function SkillDialog(props: SkillDialogProps) {
  return (
    <LazyDialogBoundary load={loadSkillDialogBody} componentProps={props} onClose={props.onClose} />
  );
}
