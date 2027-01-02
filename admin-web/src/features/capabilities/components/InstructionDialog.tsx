import type { components } from "@opengent/sdk";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Textarea } from "~/components/ui/textarea";
import { capKeys } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import {
  CAPABILITY_DESCRIPTION_MAX,
  CAPABILITY_NAME_RE,
  exceedsUtf8ByteLimit,
} from "~/features/capabilities/limits";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Instruction = components["schemas"]["Instruction"];

const MAX_INSTRUCTION_BYTES = 65536;

function sameAgentList(a: readonly AgentKind[], b: readonly AgentKind[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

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

  const [baseline] = useState(() => ({
    name,
    description,
    content,
    agents,
  }));
  const isDirty =
    name !== baseline.name ||
    description !== baseline.description ||
    content !== baseline.content ||
    !sameAgentList(agents, baseline.agents);

  const valid =
    CAPABILITY_NAME_RE.test(name.trim()) &&
    description.length <= CAPABILITY_DESCRIPTION_MAX &&
    content.trim().length > 0 &&
    !exceedsUtf8ByteLimit(content, MAX_INSTRUCTION_BYTES);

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
    invalidate: [capKeys.kind(tenant, "instruction"), capKeys.assignmentLists(tenant)],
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
                className="field-sizing-fixed max-h-64 overflow-y-auto font-mono text-xs"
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
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={t("common:actions.save")}
          onCancel={closeGuard.requestClose}
          onSubmit={() => {
            setError(null);
            save.mutate(undefined, { onError: setError });
          }}
          disabled={!valid}
          saving={save.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...closeGuard.confirmProps} />
    </Dialog>
  );
}
