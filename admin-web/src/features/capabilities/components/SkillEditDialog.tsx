import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { capKeys } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CAPABILITY_DESCRIPTION_MAX } from "~/features/capabilities/limits";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Skill = components["schemas"]["Skill"];

function sameAgentList(a: readonly AgentKind[], b: readonly AgentKind[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function SkillEditDialog({
  tenant,
  initial,
  onClose,
}: {
  tenant: string;
  initial: Skill;
  onClose: () => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [description, setDescription] = useState(initial.description ?? "");
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [error, setError] = useState<unknown>(null);
  const valid = description.length <= CAPABILITY_DESCRIPTION_MAX;
  const initialAgents = (initial.applicable_agents as AgentKind[] | undefined) ?? [];
  const dirty =
    description !== (initial.description ?? "") || !sameAgentList(agents, initialAgents);

  const save = useApiMutation({
    mutationFn: () =>
      api.skills.update({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { skill: initial.id },
        body: { description, applicable_agents: agents },
      }),
    invalidate: [
      capKeys.kind(tenant, "skill"),
      capKeys.assignmentLists(tenant),
      capKeys.marketplace(tenant),
    ],
    success: t("capabilities:skill.updated"),
    onSuccess: () => onClose(),
    toastError: false,
  });
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:skill.edit", { name: initial.name })}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field>
            <FieldLabel htmlFor="skill-name">{t("capabilities:fields.name")}</FieldLabel>
            <Input id="skill-name" className="font-mono" disabled value={initial.name} />
          </Field>
          <Field>
            <FieldLabel htmlFor="skill-description">
              {t("capabilities:fields.description")}
            </FieldLabel>
            <Input
              id="skill-description"
              maxLength={CAPABILITY_DESCRIPTION_MAX}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Field>
          <AgentPicker
            tenant={tenant}
            capability="skill"
            idPrefix="skill-agent"
            value={agents}
            onChange={setAgents}
          />
        </FieldGroup>
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={t("common:actions.save")}
          onCancel={guard.requestClose}
          onSubmit={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
          disabled={!valid}
          saving={save.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
