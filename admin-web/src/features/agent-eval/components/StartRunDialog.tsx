import { useQuery, useQueryClient } from "@tanstack/react-query";
import { PlusIcon, Trash2Icon } from "lucide-react";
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
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import {
  EVAL_VERDICT_MODES,
  type EvalArmSpec,
  type EvalRun,
  type EvalRunVerdictMode,
  evalKeys,
} from "~/features/agent-eval/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { allRouteGroupsQuery } from "~/features/model-gateway/api";

type ArmDraft = {
  id: number;
  arm_key: string;
  route_group_id: string;
  requested_model: string;
  agent_version: string;
  max_concurrency: string;
  eval_approval_id: string;
};

type StartRunDialogProps = {
  tenant: string;
  suiteId: string;
  onCreated: (run: EvalRun) => void;
  onClose: () => void;
};

function makeArm(id: number, key: string): ArmDraft {
  return {
    id,
    arm_key: key,
    route_group_id: "",
    requested_model: "",
    agent_version: "",
    max_concurrency: "1",
    eval_approval_id: "",
  };
}

export function StartRunDialog({ tenant, suiteId, onCreated, onClose }: StartRunDialogProps) {
  const { t } = useTranslation(["agentEval", "common", "status"]);
  const queryClient = useQueryClient();
  const routeGroupsQuery = useQuery(allRouteGroupsQuery(tenant));
  const routeGroups = routeGroupsQuery.data ?? [];
  const sortedRouteGroups = [
    ...routeGroups.filter((rg) => rg.status === "published"),
    ...routeGroups.filter((rg) => rg.status !== "published"),
  ];

  const [verdictMode, setVerdictMode] = useState<EvalRunVerdictMode>("advisory");
  const [nextId, setNextId] = useState(3);
  const [arms, setArms] = useState<ArmDraft[]>([makeArm(1, "control"), makeArm(2, "candidate")]);
  const [validationError, setValidationError] = useState<string | null>(null);
  const [submitError, setSubmitError] = useState<unknown>(null);
  const [submitting, setSubmitting] = useState(false);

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

  const handleSubmit = async (e: React.FormEvent) => {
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

    setSubmitting(true);
    setSubmitError(null);
    try {
      const run = await api.agentEval.startEvalRun({
        path: { suite: suiteId },
        headers: { "X-OpenGent-Tenant": tenant },
        body: {
          verdict_mode: verdictMode,
          arms: payloadArms,
        },
      });
      await queryClient.invalidateQueries({ queryKey: evalKeys.runs(tenant, suiteId) });
      toast.add({ type: "success", title: t("agentEval:startRun.started") });
      onCreated(run);
    } catch (err) {
      setSubmitError(err);
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Dialog open onOpenChange={(open) => !open && !submitting && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{t("agentEval:startRun.title")}</DialogTitle>
          <DialogDescription>{t("agentEval:startRun.description")}</DialogDescription>
        </DialogHeader>
        <form onSubmit={(e) => void handleSubmit(e)} className="flex flex-col gap-4">
          {submitError ? <ErrorAlert error={submitError} /> : null}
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
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-4">
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.requestedModel")}</FieldLabel>
                      <Input
                        value={arm.requested_model}
                        onChange={(e) => updateArm(arm.id, { requested_model: e.target.value })}
                        placeholder={t("agentEval:startRun.requestedModelPlaceholder")}
                      />
                    </Field>
                    <Field>
                      <FieldLabel>{t("agentEval:startRun.agentVersion")}</FieldLabel>
                      <Input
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
                      <Input
                        value={arm.eval_approval_id}
                        onChange={(e) => updateArm(arm.id, { eval_approval_id: e.target.value })}
                        placeholder={t("agentEval:startRun.evalApprovalPlaceholder")}
                      />
                    </Field>
                  </div>
                </FieldGroup>
              </div>
            ))}
          </div>

          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={submitting}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={submitting}>
              {submitting ? <Spinner data-icon="inline-start" /> : null}
              {t("agentEval:startRun.submit")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
