import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import {
  patchProjectInCache,
  projectListAndPagesFilters,
  removeProjectFromCache,
  upsertProjectInCache,
} from "~/features/projects/api";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Project = components["schemas"]["Project"];
type Pending = { kind: "archive" | "unarchive" | "delete"; project: Project } | null;

export function useProjectActions(tenant: string, opts: { afterDelete?: "list" } = {}) {
  const { t } = useTranslation("projects");
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const [pending, setPending] = useState<Pending>(null);
  const invalidateFilters = () => [
    ...projectListAndPagesFilters(tenant),
    { queryKey: tenantKeys.activeProjectWithMemberProbe(tenant), exact: true },
  ];
  const archive = useApiMutation({
    mutationFn: (id: string) =>
      api.projects.archive({ headers: { "X-OpenGent-Tenant": tenant }, path: { project: id } }),
    invalidateFilters,
    awaitInvalidation: false,
    success: t("archive.done"),
    onSuccess: async (updated, id) => {
      if (updated?.id) await upsertProjectInCache(queryClient, tenant, updated);
      else await patchProjectInCache(queryClient, tenant, id, { status: "archived" });
    },
  });
  const unarchive = useApiMutation({
    mutationFn: (id: string) =>
      api.projects.unarchive({ headers: { "X-OpenGent-Tenant": tenant }, path: { project: id } }),
    invalidateFilters,
    awaitInvalidation: false,
    success: t("unarchive.done"),
    onSuccess: async (updated, id) => {
      if (updated?.id) await upsertProjectInCache(queryClient, tenant, updated);
      else await patchProjectInCache(queryClient, tenant, id, { status: "active" });
    },
  });
  const remove = useApiMutation({
    mutationFn: (id: string) =>
      api.projects.delete({ headers: { "X-OpenGent-Tenant": tenant }, path: { project: id } }),
    invalidateFilters,
    awaitInvalidation: false,
    success: t("delete.done"),
    onSuccess: async (_, id) => {
      if (!(await removeProjectFromCache(queryClient, tenant, id))) return;
      return opts.afterDelete === "list"
        ? navigate({
            to: "/t/$tenantSlug/projects",
            params: { tenantSlug: tenant },
            ignoreBlocker: true,
          })
        : undefined;
    },
  });

  const run = () => {
    if (!pending) return Promise.resolve();
    const id = pending.project.id;
    if (pending.kind === "archive") return archive.mutateAsync(id);
    if (pending.kind === "unarchive") return unarchive.mutateAsync(id);
    return remove.mutateAsync(id);
  };

  const dialog = pending ? (
    <ConfirmDialog
      open
      onOpenChange={(o) => !o && setPending(null)}
      title={t(`${pending.kind}.title`)}
      description={t(`${pending.kind}.description`, { name: pending.project.name })}
      confirmLabel={t(`${pending.kind}.action`)}
      destructive={pending.kind !== "unarchive"}
      typeToConfirm={pending.kind === "delete" ? pending.project.slug : undefined}
      onConfirm={run}
    />
  ) : null;

  return {
    request: (kind: NonNullable<Pending>["kind"], project: Project) =>
      setPending({ kind, project }),
    dialog,
  };
}
