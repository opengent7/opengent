import { Autocomplete } from "@base-ui/react/autocomplete";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { PlusIcon, Trash2Icon } from "~/components/icons";
import { memo, useState } from "react";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import {
  EVAL_VERDICT_MODES,
  type EvalArmSpec,
  type EvalRun,
  type EvalRunVerdictMode,
  evalKeys,
} from "~/features/agent-eval/api";
import {
  type ActiveEvalApproval,
  EvalApprovalField,
  useActiveEvalApprovals,
} from "~/features/agent-eval/components/EvalApprovalField";
import { tenantAgentsQuery } from "~/features/agents/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

const MAX_SUGGESTIONS = 60;

type ArmDraft = {
  id: number;
  arm_key: string;
  route_group_id: string;
  requested_model: string;
  agent_version: string;
  max_concurrency: string;
  eval_approval_id: string;
  manual_approval: boolean;
};

type RouteGroupOption = {
  value: string;
  label: string;
  disabled?: boolean;
};

type StartRunDialogProps = {
  tenant: string;
  suiteId: string;
  onCreated: (run: EvalRun) => void;
  onClose: () => void;
};

function isValidArmAgentVersion(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed) return true;
  if (!/[=@]/.test(trimmed)) return false;
  let count = 0;
  for (const part of trimmed.split(",")) {
    const seg = part.trim();
    if (!seg) continue;
    const sep = seg.search(/[=@]/);
    if (sep <= 0 || sep === seg.length - 1) return false;
    const key = seg.slice(0, sep).trim();
    const ver = seg.slice(sep + 1).trim();
    if (!key || !ver) return false;
    count++;
  }
  return count > 0;
}

function makeArm(id: number, key: string): ArmDraft {
  return {
    id,
    arm_key: key,
    route_group_id: "",
    requested_model: "",
    agent_version: "",
    max_concurrency: "1",
    eval_approval_id: "",
    manual_approval: false,
  };
}

function filterSuggestions(
  suggestions: readonly string[],
  rawQuery: string,
  limit: number,
): { visible: string[]; total: number } {
  const needle = rawQuery.trim().toLowerCase();
  if (!needle) {
    return {
      visible: suggestions.slice(0, limit),
      total: suggestions.length,
    };
  }
  const exact: string[] = [];
  const partial: string[] = [];
  let total = 0;
  for (let i = 0; i < suggestions.length; i++) {
    const item = suggestions[i]!;
    const lower = item.toLowerCase();
    if (lower === needle) {
      total++;
      if (exact.length < limit) {
        exact.push(item);
        if (exact.length + partial.length > limit) partial.pop();
      }
    } else if (lower.includes(needle)) {
      total++;
      if (exact.length + partial.length < limit) {
        partial.push(item);
      }
    }
  }
  return { visible: exact.concat(partial), total };
}

function SuggestionInput({
  suggestions,
  value,
  placeholder,
  onChange,
}: {
  suggestions: readonly string[];
  value: string;
  placeholder: string;
  onChange: (value: string) => void;
}) {
  const { t } = useTranslation("common");
  const [open, setOpen] = useState(false);
  const filtered =
    open && suggestions.length > 0
      ? filterSuggestions(suggestions, value, MAX_SUGGESTIONS)
      : { visible: [], total: 0 };

  if (suggestions.length === 0) {
    return (
      <Input value={value} onChange={(e) => onChange(e.target.value)} placeholder={placeholder} />
    );
  }

  return (
    <Autocomplete.Root
      items={filtered.visible}
      filter={null}
      value={value}
      open={open}
      openOnInputClick
      onOpenChange={setOpen}
      onValueChange={onChange}
    >
      <Autocomplete.Input placeholder={placeholder} render={<Input />} />
      {open && filtered.visible.length > 0 ? (
        <Autocomplete.Portal>
          <Autocomplete.Positioner sideOffset={4} className="isolate z-50">
            <Autocomplete.Popup className="max-h-(--available-height) w-(--anchor-width) min-w-48 overflow-y-auto rounded-lg bg-popover p-1 text-popover-foreground shadow-lg ring-1 ring-border">
              <Autocomplete.List>
                {(item: string) => (
                  <Autocomplete.Item
                    key={item}
                    value={item}
                    className="flex min-h-8 cursor-default items-center rounded-md px-2 py-1.5 font-mono text-sm outline-hidden select-none data-highlighted:bg-accent data-highlighted:text-accent-foreground"
                  >
                    {item}
                  </Autocomplete.Item>
                )}
              </Autocomplete.List>
              {filtered.total > filtered.visible.length ? (
                <div className="px-2 py-1 text-xs text-muted-foreground">
                  {t("search.refineCount", {
                    count: filtered.visible.length,
                    total: filtered.total,
                  })}
                </div>
              ) : null}
            </Autocomplete.Popup>
          </Autocomplete.Positioner>
        </Autocomplete.Portal>
      ) : null}
    </Autocomplete.Root>
  );
}

const StartRunArmCard = memo(function StartRunArmCard({
  tenant,
  arm,
  index,
  canRemove,
  routeGroupOptions,
  routeGroupModelById,
  modelSuggestions,
  agentVersionSuggestions,
  activeApprovals,
  onUpdate,
  onRemove,
  onClose,
}: {
  tenant: string;
  arm: ArmDraft;
  index: number;
  canRemove: boolean;
  routeGroupOptions: RouteGroupOption[];
  routeGroupModelById: ReadonlyMap<string, string>;
  modelSuggestions: readonly string[];
  agentVersionSuggestions: readonly string[];
  activeApprovals: readonly ActiveEvalApproval[];
  onUpdate: (armId: number, patch: Partial<ArmDraft>) => void;
  onRemove: (armId: number) => void;
  onClose: () => void;
}) {
  const { t } = useTranslation("agentEval");
  return (
    <div className="flex flex-col gap-3 rounded-lg border border-border p-3">
      <div className="flex items-center justify-between gap-2">
        <span className="font-mono text-xs text-muted-foreground">#{index + 1}</span>
        {canRemove ? (
          <Button
            type="button"
            size="xs"
            variant="ghost"
            onClick={() => onRemove(arm.id)}
            aria-label={t("startRun.removeArm")}
          >
            <Trash2Icon className="size-3.5" />
          </Button>
        ) : null}
      </div>
      <FieldGroup>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field>
            <FieldLabel>{t("startRun.armKey")}</FieldLabel>
            <Input
              value={arm.arm_key}
              onChange={(e) => onUpdate(arm.id, { arm_key: e.target.value })}
              placeholder={t("startRun.armKeyPlaceholder")}
            />
          </Field>
          <Field>
            <FieldLabel>{t("startRun.routeGroup")}</FieldLabel>
            <OptionSelect
              label={`${t("startRun.routeGroup")} #${index + 1}`}
              value={arm.route_group_id || undefined}
              placeholder={t("startRun.routeGroupPlaceholder")}
              options={routeGroupOptions}
              onChange={(rgId) => {
                onUpdate(arm.id, {
                  route_group_id: rgId,
                  requested_model: arm.requested_model || routeGroupModelById.get(rgId) || "",
                });
              }}
            />
          </Field>
        </div>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field>
            <FieldLabel>{t("startRun.requestedModel")}</FieldLabel>
            <SuggestionInput
              suggestions={modelSuggestions}
              value={arm.requested_model}
              onChange={(requested_model) => onUpdate(arm.id, { requested_model })}
              placeholder={t("startRun.requestedModelPlaceholder")}
            />
          </Field>
          <Field>
            <FieldLabel>{t("startRun.agentVersion")}</FieldLabel>
            <SuggestionInput
              suggestions={agentVersionSuggestions}
              value={arm.agent_version}
              onChange={(agent_version) => onUpdate(arm.id, { agent_version })}
              placeholder={t("startRun.agentVersionPlaceholder")}
            />
          </Field>
          <Field>
            <FieldLabel>{t("startRun.maxConcurrency")}</FieldLabel>
            <Input
              type="number"
              min={1}
              max={32}
              value={arm.max_concurrency}
              onChange={(e) => onUpdate(arm.id, { max_concurrency: e.target.value })}
            />
          </Field>
          <EvalApprovalField
            label={t("startRun.evalApprovalId")}
            selectLabel={`${t("startRun.evalApprovalId")} #${index + 1}`}
            value={arm.eval_approval_id}
            manual={arm.manual_approval}
            approvals={activeApprovals}
            defaultOptionLabel={t("startRun.evalApprovalNone")}
            manualOptionLabel={t("startRun.evalApprovalManual")}
            inputPlaceholder={t("startRun.evalApprovalPlaceholder")}
            onChange={(eval_approval_id, manual_approval) =>
              onUpdate(arm.id, { eval_approval_id, manual_approval })
            }
            emptyHint={
              <FieldDescription className="text-xs">
                {t("startRun.evalApprovalEmptyHint")}{" "}
                <Link
                  to="/t/$tenantSlug/config/model-gateway"
                  params={{ tenantSlug: tenant }}
                  search={{ drawer: "magpie-plugins" }}
                  className="font-medium text-primary underline underline-offset-3"
                  onClick={onClose}
                >
                  {t("startRun.evalApprovalManageLink")}
                </Link>
              </FieldDescription>
            }
          />
        </div>
      </FieldGroup>
    </div>
  );
});

export function StartRunDialog({ tenant, suiteId, onCreated, onClose }: StartRunDialogProps) {
  const { t } = useTranslation(["agentEval", "common", "status"]);
  const routeGroupsQuery = useQuery(allRouteGroupsQuery(tenant));
  const tenantAgents = useQuery({ ...tenantAgentsQuery(tenant), retry: false });
  const activeApprovals = useActiveEvalApprovals(tenant);
  const routeGroups = routeGroupsQuery.data ?? [];
  const publishedGroups: typeof routeGroups = [];
  const otherGroups: typeof routeGroups = [];
  const routeGroupModelById = new Map<string, string>();
  for (let i = 0; i < routeGroups.length; i++) {
    const rg = routeGroups[i]!;
    routeGroupModelById.set(rg.id, rg.model_slug);
    if (rg.status === "published") publishedGroups.push(rg);
    else otherGroups.push(rg);
  }
  const sortedRouteGroups = publishedGroups.concat(otherGroups);
  const routeGroupOptions: RouteGroupOption[] = sortedRouteGroups.map((rg) => {
    const published = rg.status === "published";
    return {
      value: rg.id,
      label: published
        ? `${rg.name} (${rg.model_slug})`
        : `${rg.name} (${rg.model_slug}) — ${t(`status:routeGroup.${rg.status}`)}`,
      disabled: !published,
    };
  });
  const modelSuggestions = [
    ...new Set(sortedRouteGroups.map((rg) => rg.model_slug).filter(Boolean)),
  ];
  const agentVersionSuggestions = [
    ...new Set(
      (tenantAgents.data?.items ?? [])
        .filter((a) => a.enabled)
        .flatMap((a) => {
          const out: string[] = [];
          if (a.effective_version) out.push(`${a.agent_key}=${a.effective_version}`);
          if (a.pinned_version && a.pinned_version !== a.effective_version) {
            out.push(`${a.agent_key}=${a.pinned_version}`);
          }
          return out;
        }),
    ),
  ];

  const [verdictMode, setVerdictMode] = useState<EvalRunVerdictMode>("advisory");
  const [nextId, setNextId] = useState(3);
  const [arms, setArms] = useState<ArmDraft[]>([makeArm(1, "control"), makeArm(2, "candidate")]);
  const [validationError, setValidationError] = useState<string | null>(null);

  const start = useApiMutation({
    toastError: false,
    mutationFn: (payloadArms: EvalArmSpec[]) =>
      api.agentEval.startEvalRun({
        path: { suite: suiteId },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          verdict_mode: verdictMode,
          arms: payloadArms,
        },
      }),
    invalidate: [evalKeys.runs(tenant, suiteId)],
    success: t("agentEval:startRun.started"),
    onSuccess: (run) => onCreated(run),
  });

  const dirty =
    verdictMode !== "advisory" ||
    arms.length !== 2 ||
    arms[0]?.arm_key !== "control" ||
    arms[1]?.arm_key !== "candidate" ||
    arms.some(
      (a) =>
        a.route_group_id !== "" ||
        a.requested_model !== "" ||
        a.agent_version !== "" ||
        a.max_concurrency !== "1" ||
        a.eval_approval_id !== "",
    );
  const guard = useDirtyGuard({ dirty, blocked: start.isPending, onClose });

  const [updateArm] = useState(
    () => (armId: number, patch: Partial<ArmDraft>) =>
      setArms((prev) => prev.map((a) => (a.id === armId ? { ...a, ...patch } : a))),
  );

  const addArm = () => {
    setArms((prev) => [...prev, makeArm(nextId, `arm-${nextId}`)]);
    setNextId((n) => n + 1);
  };

  const [removeArm] = useState(
    () => (armId: number) =>
      setArms((prev) => (prev.length > 1 ? prev.filter((a) => a.id !== armId) : prev)),
  );

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    for (const arm of arms) {
      if (!arm.arm_key.trim()) {
        setValidationError(t("agentEval:validation.armKeyRequired"));
        return;
      }
      if (!arm.route_group_id) {
        setValidationError(t("agentEval:validation.routeGroupRequired"));
        return;
      }
      if (!isValidArmAgentVersion(arm.agent_version)) {
        setValidationError(t("agentEval:validation.agentVersionFormat"));
        return;
      }
    }
    setValidationError(null);

    const payloadArms: EvalArmSpec[] = arms.map((arm) => {
      const mc = Number.parseInt(arm.max_concurrency.trim(), 10);
      return {
        arm_key: arm.arm_key.trim(),
        route_group_id: arm.route_group_id,
        requested_model: arm.requested_model.trim() || undefined,
        agent_version: arm.agent_version.trim() || undefined,
        max_concurrency: Number.isFinite(mc) && mc > 0 ? mc : 1,
        eval_approval_id: arm.eval_approval_id.trim() || undefined,
      };
    });

    start.mutate(payloadArms);
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("agentEval:startRun.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:startRun.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={handleSubmit} className="flex flex-col gap-4">
          {start.error ? <ErrorAlert error={start.error} /> : null}
          {validationError ? <FieldError>{validationError}</FieldError> : null}

          <Field>
            <FieldLabel>{t("agentEval:startRun.verdictMode")}</FieldLabel>
            <OptionSelect
              label={t("agentEval:startRun.verdictMode")}
              value={verdictMode}
              options={EVAL_VERDICT_MODES.map((m) => ({
                value: m,
                label: t(`agentEval:verdictModes.${m}`),
              }))}
              onChange={(v) => setVerdictMode(v as EvalRunVerdictMode)}
            />
          </Field>

          <div className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <p className="text-sm font-medium">{t("agentEval:startRun.armsHeading")}</p>
              <Button type="button" size="xs" variant="outline" onClick={addArm}>
                <PlusIcon data-icon="inline-start" />
                {t("agentEval:startRun.addArm")}
              </Button>
            </div>
            {arms.map((arm, idx) => (
              <StartRunArmCard
                key={arm.id}
                tenant={tenant}
                arm={arm}
                index={idx}
                canRemove={arms.length > 1}
                routeGroupOptions={routeGroupOptions}
                routeGroupModelById={routeGroupModelById}
                modelSuggestions={modelSuggestions}
                agentVersionSuggestions={agentVersionSuggestions}
                activeApprovals={activeApprovals}
                onUpdate={updateArm}
                onRemove={removeArm}
                onClose={onClose}
              />
            ))}
          </div>

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              onClick={guard.requestClose}
              disabled={start.isPending}
            >
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={start.isPending}>
              {start.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:startRun.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
