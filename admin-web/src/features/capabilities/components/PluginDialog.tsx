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
import { useApiMutation } from "~/hooks/useApiMutation";

type Plugin = components["schemas"]["AgentPlugin"];
type PluginDialogProps = {
  tenant: string;
  onClose: () => void;
  onCreated: (plugin: Plugin) => void;
};

/** 新建 Agent 插件（只有租户公用一级，需求文档 §9.8）；创建后上传版本并审查确认才会下发。 */
export function PluginDialog({ tenant, onClose, onCreated }: PluginDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [agent, setAgent] = useState<"claude-code" | "codex">("claude-code");
  const [mode, setMode] = useState<"default" | "optional">("optional");
  const [error, setError] = useState<unknown>(null);
  const valid = CAPABILITY_NAME_RE.test(name) && description.length <= CAPABILITY_DESCRIPTION_MAX;
  const save = useApiMutation({
    mutationFn: () => api.agentPlugins.create({ body: { name, description, agent, mode } }),
    invalidate: [capKeys.all(tenant)],
    success: t("capabilities:plugin.created"),
    onSuccess: (p) => {
      onClose();
      onCreated(p);
    },
  });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:plugin.create")}</DialogTitle>
          <DialogDescription>{t("capabilities:plugin.description")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field data-invalid={name !== "" && !valid}>
            <FieldLabel htmlFor="plugin-name">{t("capabilities:fields.name")}</FieldLabel>
            <Input
              id="plugin-name"
              className="font-mono"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <FieldDescription>{t("capabilities:skill.nameHelp")}</FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="plugin-description">
              {t("capabilities:fields.description")}
            </FieldLabel>
            <Input
              id="plugin-description"
              maxLength={CAPABILITY_DESCRIPTION_MAX}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel>{t("capabilities:plugin.agent")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("capabilities:plugin.agent")}
              value={[agent]}
              onValueChange={(v) => v[0] && setAgent(v[0] as "claude-code" | "codex")}
            >
              <ToggleGroupItem value="claude-code">
                {t("capabilities:agents.claude-code")}
              </ToggleGroupItem>
              <ToggleGroupItem value="codex">{t("capabilities:agents.codex")}</ToggleGroupItem>
            </ToggleGroup>
          </Field>
          <Field>
            <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t("capabilities:fields.mode")}
              value={[mode]}
              onValueChange={(v) => v[0] && setMode(v[0] as "default" | "optional")}
            >
              <ToggleGroupItem value="optional">{t("capabilities:modes.optional")}</ToggleGroupItem>
              <ToggleGroupItem value="default">{t("capabilities:modes.default")}</ToggleGroupItem>
            </ToggleGroup>
            <FieldDescription>{t("capabilities:plugin.modeHelp")}</FieldDescription>
          </Field>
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
            {t("common:actions.create")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
