import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ServerIcon, SlidersHorizontalIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { DataTable } from "~/components/DataTable";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { machineKeys, targetsQuery } from "~/features/machines/api";
import { useTargetColumns } from "~/features/machines/components/TargetsPage";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type Target = components["schemas"]["Target"];
type ProjectMachinesTabProps = { tenant: string; project: Project };
type AssignDialogProps = {
  tenant: string;
  project: Project;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

/**
 * 项目可用的机器（需求文档 §10.2.15、§6.8.7）：租户共享的机器 + 指定给本项目的机器；租户管理员可以在此调整
 * 指定关系。
 */
export function ProjectMachinesTab({ tenant, project }: ProjectMachinesTabProps) {
  const { t } = useTranslation(["projects", "machines"]);
  const admin = useCan("machines.view");
  const query = useQuery(targetsQuery(tenant, project.id));
  const columns = useTargetColumns(tenant);
  const [editing, setEditing] = useState(false);
  return (
    <>
      <DataTable
        columns={columns}
        data={query.data?.items}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(x) => x.id}
        defaultHidden={["labels", "sandbox", "created"]}
        toolbar={
          admin ? (
            <Button size="sm" variant="outline" onClick={() => setEditing(true)}>
              <SlidersHorizontalIcon data-icon="inline-start" />
              {t("projects:machines.assign")}
            </Button>
          ) : null
        }
        empty={{
          icon: ServerIcon,
          title: t("projects:machines.empty"),
          description: t("projects:machines.emptyDescription"),
        }}
      />
      {admin ? (
        <AssignDialog tenant={tenant} project={project} open={editing} onOpenChange={setEditing} />
      ) : null}
    </>
  );
}

function AssignDialog({ tenant, project, open, onOpenChange }: AssignDialogProps) {
  const { t } = useTranslation(["projects", "common"]);
  const all = useQuery({ ...targetsQuery(tenant), enabled: open });
  const assignable = (all.data?.items ?? []).filter((x) => x.visibility === "projects");
  const [checked, setChecked] = useState<Record<string, boolean> | null>(null);
  const state =
    checked ??
    Object.fromEntries(assignable.map((x) => [x.id, x.project_ids.includes(project.id)]));
  const changed = assignable.filter((x) => state[x.id] !== x.project_ids.includes(project.id));
  const save = useApiMutation({
    mutationFn: async () => {
      await Promise.all(
        changed.map((x) => {
          const ids = state[x.id]
            ? [...x.project_ids, project.id]
            : x.project_ids.filter((id) => id !== project.id);
          return api.targets.setVisibility({
            path: { target: x.id },
            body: { mode: "projects", project_ids: ids },
          });
        }),
      );
    },
    invalidate: [machineKeys.targets(tenant)],
    success: t("projects:machines.saved"),
    onSuccess: () => close(false),
  });
  function close(next: boolean) {
    if (!next) setChecked(null);
    onOpenChange(next);
  }
  const onlyProject = (x: Target) => x.project_ids.length === 1 && x.project_ids[0] === project.id;
  return (
    <Dialog open={open} onOpenChange={close}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("projects:machines.assign")}</DialogTitle>
          <DialogDescription>{t("projects:machines.assignDescription")}</DialogDescription>
        </DialogHeader>
        <div className="flex max-h-72 flex-col gap-2 overflow-y-auto">
          {assignable.length === 0 && !all.isPending ? (
            <FieldDescription>{t("projects:machines.noAssignable")}</FieldDescription>
          ) : null}
          {assignable.map((x) => (
            <Field key={x.id} orientation="horizontal">
              <Checkbox
                id={`assign-${x.id}`}
                checked={state[x.id] ?? false}
                disabled={onlyProject(x)}
                onCheckedChange={(v) => setChecked({ ...state, [x.id]: Boolean(v) })}
              />
              <FieldLabel htmlFor={`assign-${x.id}`} className="font-normal">
                {x.name}
              </FieldLabel>
              {onlyProject(x) ? (
                <FieldDescription>{t("projects:machines.onlyProject")}</FieldDescription>
              ) : null}
            </Field>
          ))}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => close(false)}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={changed.length === 0 || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
