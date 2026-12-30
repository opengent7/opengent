import type { components } from "@opengent/sdk";
import { Autocomplete } from "@base-ui/react/autocomplete";
import { useQuery } from "@tanstack/react-query";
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
import { useCan } from "~/features/access/useCan";
import { capKeys } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { CAPABILITY_DESCRIPTION_MAX, CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Subagent = components["schemas"]["Subagent"];
type SubagentEffort = NonNullable<Subagent["effort"]>;

const EFFORT_OPTIONS: readonly SubagentEffort[] = ["", "low", "medium", "high", "xhigh", "max"];
const MAX_MODEL_SUGGESTIONS = 60;

type SubagentDialogProps = {
  tenant: string;
  projectId?: string;
  initial: Subagent | null;
  onClose: () => void;
};

function parseToolsText(raw: string): string[] {
  const parts = raw
    .split(/[,\n]/)
    .map((s) => s.trim())
    .filter(Boolean);
  return [...new Set(parts)];
}

function filterModelSuggestions(suggestions: readonly string[], rawQuery: string): string[] {
  const needle = rawQuery.trim().toLowerCase();
  if (!needle) return [...suggestions];
  const exact: string[] = [];
  const partial: string[] = [];
  for (const slug of suggestions) {
    const lower = slug.toLowerCase();
    if (lower === needle) {
      exact.push(slug);
    } else if (lower.includes(needle)) {
      partial.push(slug);
    }
  }
  return [...exact, ...partial];
}

export function SubagentDialog({ tenant, projectId, initial, onClose }: SubagentDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const canManageGateway = useCan("model_gateway.manage");
  const [modelFocused, setModelFocused] = useState(false);
  const routeGroups = useQuery({
    ...allRouteGroupsQuery(tenant),
    enabled: canManageGateway && modelFocused,
    retry: false,
  });
  const routeGroupsErrored = routeGroups.isError;
  const routeGroupsFetching = routeGroups.isFetching;
  const activateModelSuggestions = () => {
    if (!canManageGateway) return;
    if (!modelFocused) {
      setModelFocused(true);
      return;
    }
    if (routeGroupsErrored && !routeGroupsFetching) {
      void routeGroups.refetch();
    }
  };
  const modelSuggestions = [
    ...new Set(
      (routeGroups.data ?? [])
        .filter((rg) => rg.status === "published")
        .map((rg) => rg.model_slug)
        .filter(Boolean),
    ),
  ];
  const scope = projectId ? "project" : "tenant";
  const nameRef = useRef<HTMLInputElement>(null);
  const descRef = useRef<HTMLInputElement>(null);

  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [model, setModel] = useState(initial?.model ?? "");
  const filteredModelSuggestions = filterModelSuggestions(modelSuggestions, model);
  const visibleModelSuggestions = filteredModelSuggestions.slice(0, MAX_MODEL_SUGGESTIONS);
  const [effort, setEffort] = useState<SubagentEffort>((initial?.effort as SubagentEffort) ?? "");
  const [toolsText, setToolsText] = useState((initial?.tools ?? []).join(", "));
  const [prompt, setPrompt] = useState(initial?.prompt ?? "");
  const [agents, setAgents] = useState<AgentKind[]>(
    (initial?.applicable_agents as AgentKind[] | undefined) ?? [],
  );
  const [error, setError] = useState<unknown>(null);

  const sig = JSON.stringify([name, description, model, effort, toolsText, prompt, agents]);
  const [baseline] = useState(sig);
  const isDirty = sig !== baseline;

  const valid =
    CAPABILITY_NAME_RE.test(name.trim()) &&
    description.length <= CAPABILITY_DESCRIPTION_MAX &&
    prompt.trim().length > 0 &&
    new TextEncoder().encode(prompt).length <= 65536;

  const save = useApiMutation({
    mutationFn: () => {
      const tools = parseToolsText(toolsText);
      return initial
        ? api.subagents.update({
            headers: { "X-OpenGent-Tenant": tenant },
            path: { subagent: initial.id },
            body: {
              description,
              model: model.trim(),
              effort,
              tools,
              prompt,
              applicable_agents: agents,
            },
          })
        : api.subagents.create({
            headers: { "X-OpenGent-Tenant": tenant },
            body: {
              scope,
              project_id: projectId,
              name: name.trim(),
              description,
              model: model.trim() || undefined,
              effort: effort || undefined,
              tools,
              prompt,
              applicable_agents: agents,
            },
          });
    },
    invalidate: [capKeys.kind(tenant, "subagent"), capKeys.assignmentLists(tenant)],
    success: initial ? t("capabilities:subagent.updated") : t("capabilities:subagent.created"),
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
              ? t("capabilities:subagent.edit", { name: initial.name })
              : t("capabilities:subagent.create")}
          </DialogTitle>
          <DialogDescription>{t("capabilities:subagent.description")}</DialogDescription>
        </DialogHeader>
        <div className="max-h-[65vh] overflow-y-auto pr-1">
          <FieldGroup>
            {error ? <ErrorAlert error={error} /> : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor="subagent-name">{t("capabilities:fields.name")}</FieldLabel>
                <Input
                  ref={nameRef}
                  id="subagent-name"
                  className="font-mono"
                  disabled={Boolean(initial)}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
                <FieldDescription>{t("capabilities:skill.nameHelp")}</FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="subagent-desc">
                  {t("capabilities:fields.description")}
                </FieldLabel>
                <Input
                  ref={descRef}
                  id="subagent-desc"
                  maxLength={CAPABILITY_DESCRIPTION_MAX}
                  value={description}
                  onChange={(e) => setDescription(e.target.value)}
                />
              </Field>
            </div>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor="subagent-model">{t("capabilities:subagent.model")}</FieldLabel>
                {canManageGateway ? (
                  <Autocomplete.Root
                    items={visibleModelSuggestions}
                    filter={null}
                    value={model}
                    openOnInputClick
                    onValueChange={(next) => setModel(next)}
                    onOpenChange={(open) => {
                      if (open) activateModelSuggestions();
                    }}
                  >
                    <Autocomplete.Input
                      id="subagent-model"
                      placeholder={t("capabilities:subagent.modelPlaceholder")}
                      onFocus={activateModelSuggestions}
                      onClick={activateModelSuggestions}
                      render={<Input className="font-mono" />}
                    />
                    {modelSuggestions.length > 0 ? (
                      <Autocomplete.Portal>
                        <Autocomplete.Positioner sideOffset={4} className="isolate z-50">
                          <Autocomplete.Popup className="max-h-(--available-height) w-(--anchor-width) min-w-48 overflow-y-auto rounded-lg bg-popover p-1 text-popover-foreground shadow-lg ring-1 ring-border">
                            <Autocomplete.Empty className="px-2 py-1.5 text-xs text-muted-foreground empty:hidden">
                              {t("capabilities:subagent.modelNoMatch")}
                            </Autocomplete.Empty>
                            <Autocomplete.List>
                              {(slug: string) => (
                                <Autocomplete.Item
                                  key={slug}
                                  value={slug}
                                  className="flex min-h-8 cursor-default items-center rounded-md px-2 py-1.5 font-mono text-sm outline-hidden select-none data-highlighted:bg-accent data-highlighted:text-accent-foreground"
                                >
                                  {slug}
                                </Autocomplete.Item>
                              )}
                            </Autocomplete.List>
                            {filteredModelSuggestions.length > MAX_MODEL_SUGGESTIONS ? (
                              <div className="px-2 py-1 text-xs text-muted-foreground">
                                {t("common:search.refineCount", {
                                  count: visibleModelSuggestions.length,
                                  total: filteredModelSuggestions.length,
                                })}
                              </div>
                            ) : null}
                          </Autocomplete.Popup>
                        </Autocomplete.Positioner>
                      </Autocomplete.Portal>
                    ) : null}
                  </Autocomplete.Root>
                ) : (
                  <Input
                    id="subagent-model"
                    className="font-mono"
                    placeholder={t("capabilities:subagent.modelPlaceholder")}
                    value={model}
                    onChange={(e) => setModel(e.target.value)}
                  />
                )}
              </Field>
              <Field>
                <FieldLabel>{t("capabilities:subagent.effort")}</FieldLabel>
                <OptionSelect
                  label={t("capabilities:subagent.effort")}
                  value={effort}
                  onChange={(v) => setEffort(v as SubagentEffort)}
                  options={EFFORT_OPTIONS.map((value) => ({
                    value,
                    label: t(`capabilities:subagent.efforts.${value || "default"}`),
                  }))}
                />
                <FieldDescription>{t("capabilities:subagent.effortHelp")}</FieldDescription>
              </Field>
            </div>
            <Field>
              <FieldLabel htmlFor="subagent-tools">{t("capabilities:subagent.tools")}</FieldLabel>
              <Input
                id="subagent-tools"
                className="font-mono"
                placeholder={t("capabilities:subagent.toolsPlaceholder")}
                value={toolsText}
                onChange={(e) => setToolsText(e.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="subagent-prompt">{t("capabilities:subagent.prompt")}</FieldLabel>
              <Textarea
                id="subagent-prompt"
                rows={9}
                className="font-mono text-xs"
                placeholder={t("capabilities:subagent.promptPlaceholder")}
                value={prompt}
                onChange={(e) => setPrompt(e.target.value)}
              />
            </Field>
            <AgentPicker
              tenant={tenant}
              capability="subagent"
              idPrefix="subagent-agent"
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
