import type { components } from "@opengent/sdk";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ServerIcon, SlidersHorizontalIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { machineKeys, targetsQuery } from "~/features/machines/api";
import { useTargetColumns } from "~/features/machines/components/TargetsPage";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Project = components["schemas"]["Project"];
type Target = components["schemas"]["Target"];
type ProjectMachinesTabProps = { tenant: string; project: Project };
type AssignDialogProps = {
  tenant: string;
  project: Project;
  open: boolean;
  onOpenChange: (open: boolean) => void;
};

export function ProjectMachinesTab({ tenant, project }: ProjectMachinesTabProps) {
  const { t } = useTranslation(["projects", "machines"]);
  const admin = useCan("machines.view");
  const query = useQuery(targetsQuery(tenant, project.id));
  const columns = useTargetColumns(tenant, { linkToDetail: admin });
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
          action: admin ? (
            <Button variant="outline" size="sm" onClick={() => setEditing(true)}>
              <SlidersHorizontalIcon data-icon="inline-start" />
              {t("projects:machines.emptyAction")}
            </Button>
          ) : undefined,
        }}
      />
      {admin ? (
        <AssignDialog tenant={tenant} project={project} open={editing} onOpenChange={setEditing} />
      ) : null}
    </>
  );
}

async function saveProjectMachineAssignments(args: {
  tenant: string;
  projectId: string;
  changed: Target[];
  isChecked: (x: Target) => boolean;
  queryClient: ReturnType<typeof useQueryClient>;
}): Promise<void> {
  try {
    const results = await Promise.allSettled(
      args.changed.map((x) => {
        const ids = args.isChecked(x)
          ? [...x.project_ids, args.projectId]
          : x.project_ids.filter((id) => id !== args.projectId);
        return api.targets.setVisibility({
          headers: { "X-OpenGent-Tenant": args.tenant },
          path: { target: x.id },
          body: { mode: "projects", project_ids: ids },
        });
      }),
    );
    const failed = results.find((r): r is PromiseRejectedResult => r.status === "rejected");
    if (failed) throw failed.reason;
  } finally {
    await Promise.all([
      args.queryClient.invalidateQueries({ queryKey: machineKeys.targetLists(args.tenant) }),
      ...args.changed.map(({ id }) =>
        args.queryClient.invalidateQueries({
          queryKey: machineKeys.target(args.tenant, id),
          exact: true,
        }),
      ),
    ]);
  }
}

function AssignDialog({ tenant, project, open, onOpenChange }: AssignDialogProps) {
  const { t } = useTranslation(["projects", "common"]);
  const queryClient = useQueryClient();
  const all = useQuery({ ...targetsQuery(tenant), enabled: open });
  const assignable = (all.data?.items ?? []).filter((x) => x.visibility === "projects");
  const [overrides, setOverrides] = useState<Record<string, boolean>>({});
  const isChecked = (x: Target) => overrides[x.id] ?? x.project_ids.includes(project.id);
  const changed = assignable.filter((x) => isChecked(x) !== x.project_ids.includes(project.id));
  const save = useApiMutation({
    mutationFn: () =>
      saveProjectMachineAssignments({
        tenant,
        projectId: project.id,
        changed,
        isChecked,
        queryClient,
      }),
    success: t("projects:machines.saved"),
    onSuccess: () => close(false),
    toastError: false,
  });
  function close(next: boolean) {
    if (!next) {
      setOverrides({});
      save.reset();
    }
    onOpenChange(next);
  }
  const guard = useDirtyGuard({
    dirty: changed.length > 0,
    blocked: save.isPending,
    onClose: () => close(false),
  });
  const onlyProject = (x: Target) => x.project_ids.length === 1 && x.project_ids[0] === project.id;
  return (
    <Dialog open={open} onOpenChange={(next) => (next ? close(true) : guard.onOpenChange(false))}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("projects:machines.assign")}</DialogTitle>
          <DialogDescription>{t("projects:machines.assignDescription")}</DialogDescription>
        </DialogHeader>
        {save.error ? <ErrorAlert error={save.error} /> : null}
        <div className="flex max-h-72 flex-col gap-2 overflow-y-auto">
          {all.isPending ? (
            <Skeleton className="h-24" />
          ) : all.isError ? (
            <ErrorAlert error={all.error} onRetry={() => void all.refetch()} />
          ) : assignable.length === 0 ? (
            <FieldDescription>{t("projects:machines.noAssignable")}</FieldDescription>
          ) : (
            assignable.map((x) => (
              <Field key={x.id} orientation="horizontal">
                <Checkbox
                  id={`assign-${x.id}`}
                  checked={isChecked(x)}
                  disabled={onlyProject(x) || save.isPending}
                  onCheckedChange={(v) => setOverrides((prev) => ({ ...prev, [x.id]: Boolean(v) }))}
                />
                <FieldLabel htmlFor={`assign-${x.id}`} className="font-normal">
                  {x.name}
                </FieldLabel>
                {onlyProject(x) ? (
                  <FieldDescription>{t("projects:machines.onlyProject")}</FieldDescription>
                ) : null}
              </Field>
            ))
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" disabled={save.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button disabled={changed.length === 0 || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
