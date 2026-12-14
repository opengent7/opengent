import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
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
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Plugin = components["schemas"]["AgentPlugin"];
type PluginDialogProps = {
  tenant: string;
  initial?: Plugin | null;
  onClose: () => void;
  onCreated?: (plugin: Plugin) => void;
};

export function PluginDialog({ tenant, initial, onClose, onCreated }: PluginDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [agent, setAgent] = useState<"claude-code" | "codex">(initial?.agent ?? "claude-code");
  const [mode, setMode] = useState<"default" | "optional">("optional");
  const [error, setError] = useState<unknown>(null);
  const valid = CAPABILITY_NAME_RE.test(name) && description.length <= CAPABILITY_DESCRIPTION_MAX;
  const save = useApiMutation({
    mutationFn: () =>
      initial
        ? api.agentPlugins.update({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { plugin: initial.id },
            body: { description },
          })
        : api.agentPlugins.create({
            headers: { "X-OpenGent-Tenant": tenant },
            body: { name, description, agent, mode },
          }),
    invalidate: [capKeys.all(tenant)],
    success: initial ? t("capabilities:plugin.updated") : t("capabilities:plugin.created"),
    onSuccess: (p) => {
      onClose();
      if (!initial) onCreated?.(p);
    },
    toastError: false,
  });
  const dirty =
    name !== (initial?.name ?? "") ||
    description !== (initial?.description ?? "") ||
    (!initial && (agent !== "claude-code" || mode !== "optional"));
  const guard = useDirtyGuard({ dirty, blocked: save.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("capabilities:plugin.edit", { name: initial.name })
              : t("capabilities:plugin.create")}
          </DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {error ? <ErrorAlert error={error} /> : null}
          <Field data-invalid={name !== "" && !valid}>
            <FieldLabel htmlFor="plugin-name">{t("capabilities:fields.name")}</FieldLabel>
            <Input
              id="plugin-name"
              className="font-mono"
              disabled={Boolean(initial)}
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
          {initial ? null : (
            <>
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
                  <ToggleGroupItem value="optional">
                    {t("capabilities:modes.optional")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="default">
                    {t("capabilities:modes.default")}
                  </ToggleGroupItem>
                </ToggleGroup>
                <FieldDescription>{t("capabilities:plugin.modeHelp")}</FieldDescription>
              </Field>
            </>
          )}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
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
            {initial ? t("common:actions.save") : t("common:actions.create")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
