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

const loadSkillEditDialog = () =>
  import("~/features/capabilities/components/SkillEditDialog").then((m) => ({
    default: m.SkillEditDialog,
  }));

export function SkillDialog(props: SkillDialogProps) {
  if (props.initial) {
    return (
      <LazyDialogBoundary
        load={loadSkillEditDialog}
        componentProps={{
          tenant: props.tenant,
          initial: props.initial,
          onClose: props.onClose,
        }}
        onClose={props.onClose}
      />
    );
  }
  return (
    <LazyDialogBoundary load={loadSkillDialogBody} componentProps={props} onClose={props.onClose} />
  );
}
