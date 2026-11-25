import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { capKeys } from "~/features/capabilities/api";
import { CAPABILITY_DESCRIPTION_MAX, CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { useApiMutation } from "~/hooks/useApiMutation";

type Skill = components["schemas"]["Skill"];

type SkillDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Skill | null;
  onClose: () => void;
  onCreated?: (s: Skill) => void;
};

/** 新建或修改 Skill 的元数据；内容通过上传版本提供。 */
export function SkillDialog({ tenant, projectId, initial, onClose, onCreated }: SkillDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial?.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [mode, setMode] = useState<"default" | "optional">("default");
  const [error, setError] = useState<unknown>(null);
  const valid = CAPABILITY_NAME_RE.test(name) && description.length <= CAPABILITY_DESCRIPTION_MAX;
  const save = useApiMutation({
    mutationFn: () =>
      initial
        ? api.skills.update({
            path: { skill: initial.id },
            body: { description, applicable_agents: agents },
          })
        : api.skills.create({
            body: {
              scope: projectId ? "project" : "tenant",
              project_id: projectId,
              name,
              description,
              applicable_agents: agents,
              mode,
            },
          }),
    invalidate: [capKeys.all(tenant)],
    success: initial ? t("capabilities:skill.updated") : t("capabilities:skill.created"),
    onSuccess: (s) => {
      onClose();
      onCreated?.(s);
    },
  });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("capabilities:skill.edit", { name: initial.name })
              : t("capabilities:skill.create")}
          </DialogTitle>
          <DialogDescription>{t("capabilities:skill.description")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field data-invalid={name !== "" && !valid}>
            <FieldLabel htmlFor="skill-name">{t("capabilities:fields.name")}</FieldLabel>
            <Input
              id="skill-name"
              className="font-mono"
              disabled={Boolean(initial)}
              placeholder="code-review"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <FieldDescription>{t("capabilities:skill.nameHelp")}</FieldDescription>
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
          <AgentPicker idPrefix="skill-agent" value={agents} onChange={setAgents} />
          {initial ? null : (
            <Field>
              <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
              <ToggleGroup
                variant="outline"
                size="sm"
                aria-label={t("capabilities:fields.mode")}
                value={[mode]}
                onValueChange={(v) => v[0] && setMode(v[0] as "default" | "optional")}
              >
                <ToggleGroupItem value="default">{t("capabilities:modes.default")}</ToggleGroupItem>
                <ToggleGroupItem value="optional">
                  {t("capabilities:modes.optional")}
                </ToggleGroupItem>
              </ToggleGroup>
              <FieldDescription>{t("capabilities:modeHelp")}</FieldDescription>
            </Field>
          )}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || save.isPending}
            onClick={() => {
              setError(null);
              save.mutate(undefined, { onError: setError });
            }}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
