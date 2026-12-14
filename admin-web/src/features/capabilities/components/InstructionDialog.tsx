import type { components } from "@opengent/sdk";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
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
import { Textarea } from "~/components/ui/textarea";
import { capKeys } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CAPABILITY_DESCRIPTION_MAX, CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Instruction = components["schemas"]["Instruction"];

type InstructionDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Instruction | null;
  onClose: () => void;
};

export function InstructionDialog({ tenant, projectId, initial, onClose }: InstructionDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const scope = projectId ? "project" : "tenant";
  const nameRef = useRef<HTMLInputElement>(null);
  const descRef = useRef<HTMLInputElement>(null);

  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [content, setContent] = useState(initial?.content ?? "");
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial?.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [error, setError] = useState<unknown>(null);

  const sig = JSON.stringify([name, description, content, agents]);
  const [baseline] = useState(sig);
  const isDirty = sig !== baseline;

  const valid =
    CAPABILITY_NAME_RE.test(name.trim()) &&
    description.length <= CAPABILITY_DESCRIPTION_MAX &&
    content.trim().length > 0 &&
    new TextEncoder().encode(content).length <= 65536;

  const save = useApiMutation({
    mutationFn: () =>
      initial
        ? api.instructions.update({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { instruction: initial.id },
            body: {
              description,
              content,
              applicable_agents: agents,
            },
          })
        : api.instructions.create({
            headers: { "X-OpenGent-Tenant": tenant },
            body: {
              scope,
              project_id: projectId,
              name: name.trim(),
              description,
              content,
              applicable_agents: agents,
            },
          }),
    invalidate: [capKeys.all(tenant)],
    success: initial
      ? t("capabilities:instruction.updated")
      : t("capabilities:instruction.created"),
    onSuccess: onClose,
    toastError: false,
  });

  const closeGuard = useDirtyGuard({
    dirty: isDirty,
    onClose,
    blocked: save.isPending,
  });

  return (
    <Dialog open onOpenChange={closeGuard.onOpenChange}>
      <DialogContent className="sm:max-w-2xl" initialFocus={initial ? descRef : nameRef}>
        <DialogHeader>
          <DialogTitle>
            {initial
              ? t("capabilities:instruction.edit", { name: initial.name })
              : t("capabilities:instruction.create")}
          </DialogTitle>
          <DialogDescription>{t("capabilities:instruction.description")}</DialogDescription>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto pr-1">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor="instruction-name">{t("capabilities:fields.name")}</FieldLabel>
                <Input
                  ref={nameRef}
                  id="instruction-name"
                  className="font-mono"
                  disabled={Boolean(initial)}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
                <FieldDescription>{t("capabilities:skill.nameHelp")}</FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="instruction-desc">
                  {t("capabilities:fields.description")}
                </FieldLabel>
                <Input
                  ref={descRef}
                  id="instruction-desc"
                  maxLength={CAPABILITY_DESCRIPTION_MAX}
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                />
              </Field>
            </div>
            <Field>
              <FieldLabel htmlFor="instruction-content">
                {t("capabilities:instruction.content")}
              </FieldLabel>
              <Textarea
                id="instruction-content"
                rows={10}
                className="font-mono text-xs"
                placeholder={t("capabilities:instruction.contentPlaceholder")}
                value={content}
                onChange={(e) => setContent(e.target.value)}
              />
              <FieldDescription>{t("capabilities:instruction.contentHelp")}</FieldDescription>
            </Field>
            <AgentPicker
              tenant={tenant}
              idPrefix="instruction-agent"
              value={agents}
              onChange={setAgents}
            />
          </FieldGroup>
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={closeGuard.requestClose}>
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
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}
