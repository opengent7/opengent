import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { PlusIcon, Trash2Icon } from "~/components/icons";
import { useId, useState } from "react";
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
import { tenantAgentsQuery } from "~/features/agents/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery, providerPluginsQuery } from "~/features/model-gateway/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

const APPROVAL_NONE = "__none__";
const APPROVAL_MANUAL = "__manual__";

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

export function StartRunDialog({ tenant, suiteId, onCreated, onClose }: StartRunDialogProps) {
  const { t } = useTranslation(["agentEval", "common", "status"]);
  const listId = useId();
  const routeGroupsQuery = useQuery(allRouteGroupsQuery(tenant));
  const tenantAgents = useQuery({ ...tenantAgentsQuery(tenant), retry: false });
  const providerPlugins = useQuery({ ...providerPluginsQuery(tenant), retry: false });
  const routeGroups = routeGroupsQuery.data ?? [];
  const sortedRouteGroups = [
    ...routeGroups.filter((rg) => rg.status === "published"),
    ...routeGroups.filter((rg) => rg.status !== "published"),
  ];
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
  const activeApprovals = (providerPlugins.data?.items ?? []).flatMap((p) =>
    p.active_eval_approval
      ? [
          {
            id: p.active_eval_approval.id,
            label: `${p.display_name || p.provider_id || p.spec} (${p.active_eval_approval.id})`,
          },
        ]
      : [],
  );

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

  const updateArm = (armId: number, patch: Partial<ArmDraft>) => {
    setArms((prev) => prev.map((a) => (a.id === armId ? { ...a, ...patch } : a)));
  };

  const addArm = () => {
    setArms((prev) => [...prev, makeArm(nextId, `arm-${nextId}`)]);
    setNextId((n) => n + 1);
  };

  const removeArm = (armId: number) => {
    setArms((prev) => (prev.length > 1 ? prev.filter((a) => a.id !== armId) : prev));
  };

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
              <div key={arm.id} className="flex flex-col gap-3 rounded-lg border border-border p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono text-xs text-muted-foreground">#{idx + 1}</span>
                  {arms.length > 1 ? (
                    <Button
                      type="button"
                      size="xs"
                      variant="ghost"
                      onClick={() => removeArm(arm.id)}
                      aria-label={t("agentEval:startRun.removeArm")}
                    >
                      <Trash2Icon className="size-3.5" />
                    </Button>
                  ) : null}
                </div>
                <FieldGroup>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.armKey")}</FieldLabel>
                      <Input
                        value={arm.arm_key}
                        onChange={(e) => updateArm(arm.id, { arm_key: e.target.value })}
                        placeholder={t("agentEval:startRun.armKeyPlaceholder")}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.routeGroup")}</FieldLabel>
                      <OptionSelect
                        label={`${t("agentEval:startRun.routeGroup")} #${idx + 1}`}
                        value={arm.route_group_id || undefined}
                        placeholder={t("agentEval:startRun.routeGroupPlaceholder")}
                        options={sortedRouteGroups.map((rg) => {
                          const published = rg.status === "published";
                          return {
                            value: rg.id,
                            label: published
                              ? `${rg.name} (${rg.model_slug})`
                              : `${rg.name} (${rg.model_slug}) — ${t(`status:routeGroup.${rg.status}`)}`,
                            disabled: !published,
                          };
                        })}
                        onChange={(rgId) => {
                          const found = routeGroups.find((g) => g.id === rgId);
                          updateArm(arm.id, {
                            route_group_id: rgId,
                            requested_model: arm.requested_model || found?.model_slug || "",
                          });
                        }}
                      />
                    </Field>
                  </div>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.requestedModel")}</FieldLabel>
                      <Input
                        list={modelSuggestions.length > 0 ? `${listId}-models` : undefined}
                        value={arm.requested_model}
                        onChange={(e) => updateArm(arm.id, { requested_model: e.target.value })}
                        placeholder={t("agentEval:startRun.requestedModelPlaceholder")}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.agentVersion")}</FieldLabel>
                      <Input
                        list={agentVersionSuggestions.length > 0 ? `${listId}-agents` : undefined}
                        value={arm.agent_version}
                        onChange={(e) => updateArm(arm.id, { agent_version: e.target.value })}
                        placeholder={t("agentEval:startRun.agentVersionPlaceholder")}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.maxConcurrency")}</FieldLabel>
                      <Input
                        type="number"
                        min={1}
                        max={32}
                        value={arm.max_concurrency}
                        onChange={(e) => updateArm(arm.id, { max_concurrency: e.target.value })}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.evalApprovalId")}</FieldLabel>
                      <OptionSelect
                        label={`${t("agentEval:startRun.evalApprovalId")} #${idx + 1}`}
                        value={
                          arm.manual_approval
                            ? APPROVAL_MANUAL
                            : arm.eval_approval_id
                              ? activeApprovals.some((a) => a.id === arm.eval_approval_id)
                                ? arm.eval_approval_id
                                : APPROVAL_MANUAL
                              : APPROVAL_NONE
                        }
                        options={[
                          { value: APPROVAL_NONE, label: t("agentEval:startRun.evalApprovalNone") },
                          ...activeApprovals.map((a) => ({ value: a.id, label: a.label })),
                          {
                            value: APPROVAL_MANUAL,
                            label: t("agentEval:startRun.evalApprovalManual"),
                          },
                        ]}
                        onChange={(v) => {
                          if (v === APPROVAL_NONE) {
                            updateArm(arm.id, { eval_approval_id: "", manual_approval: false });
                          } else if (v === APPROVAL_MANUAL) {
                            updateArm(arm.id, { manual_approval: true });
                          } else {
                            updateArm(arm.id, { eval_approval_id: v, manual_approval: false });
                          }
                        }}
                      />
                      {arm.manual_approval ||
                      (arm.eval_approval_id !== "" &&
                        !activeApprovals.some((a) => a.id === arm.eval_approval_id)) ? (
                        <Input
                          className="mt-1.5 font-mono text-xs"
                          value={arm.eval_approval_id}
                          onChange={(e) => updateArm(arm.id, { eval_approval_id: e.target.value })}
                          placeholder={t("agentEval:startRun.evalApprovalPlaceholder")}
                        />
                      ) : activeApprovals.length === 0 ? (
                        <FieldDescription className="text-xs">
                          {t("agentEval:startRun.evalApprovalEmptyHint")}{" "}
                          <Link
                            to="/t/$tenantSlug/config/model-gateway"
                            params={{ tenantSlug: tenant }}
                            search={{ drawer: "magpie-plugins" }}
                            className="font-medium text-primary underline underline-offset-3"
                            onClick={onClose}
                          >
                            {t("agentEval:startRun.evalApprovalManageLink")}
                          </Link>
                        </FieldDescription>
                      ) : null}
                    </Field>
                  </div>
                </FieldGroup>
              </div>
            ))}
          </div>

          {modelSuggestions.length > 0 ? (
            <datalist id={`${listId}-models`}>
              {modelSuggestions.map((slug) => (
                <option key={slug} value={slug} />
              ))}
            </datalist>
          ) : null}
          {agentVersionSuggestions.length > 0 ? (
            <datalist id={`${listId}-agents`}>
              {agentVersionSuggestions.map((v) => (
                <option key={v} value={v} />
              ))}
            </datalist>
          ) : null}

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
