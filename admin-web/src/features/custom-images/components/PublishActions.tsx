import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArchiveIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import {
  type CustomImage,
  type CustomImageRevision,
  customImageKeys,
  imagePolicyQuery,
  projectImagesInvalidationKey,
} from "~/features/custom-images/api";
import { blockingBuildId, imageErrorMessage } from "~/features/custom-images/errors";
import { REVISION_ROLLOUTS, type RevisionRollout } from "~/features/custom-images/switches";
import { instanceKeys } from "~/features/instances/api";
import { useApiMutation } from "~/hooks/useApiMutation";

export function revisionPublishable(r: Pick<CustomImageRevision, "approval_status">): boolean {
  return r.approval_status === "not_required" || r.approval_status === "approved";
}

type PublishErrorProps = { tenant: string; error: unknown };

function PublishError({ tenant, error }: PublishErrorProps) {
  const { t } = useTranslation("customImages");
  const buildId = blockingBuildId(error);
  return (
    <div className="flex flex-col gap-2">
      <ErrorAlert error={error} message={imageErrorMessage(error, "publish")} />
      {buildId ? (
        <Link
          to="/t/$tenantSlug/config/custom-images/builds/$buildId"
          params={{ tenantSlug: tenant, buildId }}
          search={{ tab: "scan" }}
          className="text-sm text-primary hover:underline"
        >
          {t("publish.openBuild", { id: buildId })}
        </Link>
      ) : null}
    </div>
  );
}

type PublishRevisionDialogProps = {
  tenant: string;
  image: CustomImage;
  revision: number | null;
  onClose: () => void;
};

export function PublishRevisionDialog({
  tenant,
  image,
  revision,
  onClose,
}: PublishRevisionDialogProps) {
  const { t } = useTranslation("customImages");
  const [error, setError] = useState<unknown>(null);
  const [rollout, setRollout] = useState<RevisionRollout>();
  const policy = useQuery({ ...imagePolicyQuery(tenant), enabled: revision !== null });
  const selected = rollout ?? policy.data?.revision_rollout;
  const publish = useApiMutation({
    mutationFn: (n: number) =>
      api.customImages.publish({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
        body: { revision: n, ...(rollout ? { rollout } : {}) },
      }),
    invalidateFilters: () => [
      { queryKey: customImageKeys.detail(tenant, image.id), exact: true },
      { queryKey: customImageKeys.lists(tenant) },
      { queryKey: customImageKeys.instances(tenant, image.id) },
      { queryKey: projectImagesInvalidationKey(tenant, image) },
      { queryKey: instanceKeys.lists(tenant) },
      {
        queryKey: [...instanceKeys.all(tenant), "detail"],
        predicate: ({ queryKey }) => queryKey.length === 5,
      },
    ],
    success: (_img, n) => t("publish.done", { n }),
    toastError: false,
  });
  return (
    <ConfirmDialog
      open={revision !== null}
      onOpenChange={(o) => {
        if (!o) {
          setError(null);
          setRollout(undefined);
          onClose();
        }
      }}
      title={t("publish.title", { n: revision ?? 0 })}
      description={
        image.published_revision
          ? t("publish.replaceDescription", {
              name: image.name,
              n: revision ?? 0,
              current: image.published_revision,
            })
          : t("publish.description", { name: image.name, n: revision ?? 0 })
      }
      error={error ? <PublishError tenant={tenant} error={error} /> : null}
      confirmLabel={t("publish.action")}
      onConfirm={async () => {
        if (revision === null) return;
        setError(null);
        try {
          await publish.mutateAsync(revision);
        } catch (err) {
          setError(err);
          throw err;
        }
      }}
    >
      <Field>
        <FieldLabel>{t("publish.rollout")}</FieldLabel>
        <ToggleGroup
          variant="outline"
          size="sm"
          className="flex-wrap"
          aria-label={t("publish.rollout")}
          value={selected ? [selected] : []}
          onValueChange={(v) => v[0] && setRollout(v[0] as RevisionRollout)}
        >
          {REVISION_ROLLOUTS.map((x) => (
            <ToggleGroupItem key={x} value={x}>
              {t(`imageSwitches.rollouts.${x}`)}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <FieldDescription>
          {policy.data
            ? t("publish.rolloutHelp", {
                policy: t(`imageSwitches.rollouts.${policy.data.revision_rollout}`),
              })
            : t("publish.rolloutFollowPolicy")}
        </FieldDescription>
      </Field>
    </ConfirmDialog>
  );
}

type DeprecateImageButtonProps = { tenant: string; image: CustomImage };

export function DeprecateImageButton({ tenant, image }: DeprecateImageButtonProps) {
  const { t } = useTranslation("customImages");
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const deprecate = useApiMutation({
    mutationFn: () =>
      api.customImages.deprecate({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
      }),
    invalidateFilters: () => [
      { queryKey: customImageKeys.detail(tenant, image.id), exact: true },
      { queryKey: customImageKeys.lists(tenant) },
      { queryKey: projectImagesInvalidationKey(tenant, image) },
    ],
    success: t("deprecate.done"),
    toastError: false,
  });
  if (image.status !== "active" || !image.published_revision) return null;
  return (
    <>
      <Button
        variant="outline"
        size="sm"
        onClick={() => {
          setError(null);
          setOpen(true);
        }}
      >
        <ArchiveIcon data-icon="inline-start" />
        {t("deprecate.action")}
      </Button>
      <ConfirmDialog
        open={open}
        onOpenChange={setOpen}
        title={t("deprecate.title")}
        description={t("deprecate.description", { name: image.name })}
        error={
          error ? (
            <ErrorAlert error={error} message={imageErrorMessage(error, "deprecate")} />
          ) : null
        }
        confirmLabel={t("deprecate.action")}
        destructive
        onConfirm={async () => {
          setError(null);
          try {
            await deprecate.mutateAsync();
          } catch (err) {
            setError(err);
            throw err;
          }
        }}
      />
    </>
  );
}
