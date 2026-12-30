import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { HistoryIcon } from "~/components/icons";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Badge } from "~/components/ui/badge";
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
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import {
  type CustomImage,
  type CustomImageRevision,
  customImageKeys,
  revisionsQuery,
} from "~/features/custom-images/api";
import {
  PublishRevisionDialog,
  revisionPublishable,
} from "~/features/custom-images/components/PublishActions";
import { PublishedBuildsCard } from "~/features/custom-images/components/PublishedBuildsCard";
import { SpecSummary } from "~/features/custom-images/components/SpecSummary";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useRowWindow } from "~/hooks/useRowWindow";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type RevisionsTabProps = {
  tenant: string;
  image: CustomImage;
  canViewBuilds?: boolean;
  canManage: boolean;
  canApprove: boolean;
  onBuild: (revision: number) => void;
};

export function RevisionsTab({
  tenant,
  image,
  canManage,
  canViewBuilds = canManage,
  canApprove,
  onBuild,
}: RevisionsTabProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(revisionsQuery(tenant, image.id));
  const [viewing, setViewing] = useState<CustomImageRevision | null>(null);
  const [approving, setApproving] = useState<CustomImageRevision | null>(null);
  const [rejecting, setRejecting] = useState<CustomImageRevision | null>(null);
  const [publishing, setPublishing] = useState<number | null>(null);
  const rows = query.data?.items.toSorted((a, b) => b.revision - a.revision);
  const approve = useApiMutation({
    mutationFn: (r: CustomImageRevision) =>
      api.customImages.approveRevision({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id, revision: r.revision },
      }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: (r) => t("customImages:review.approved", { n: r.revision }),
    error: (err) => imageErrorMessage(err, "review"),
  });

  const columns: ColumnDef<CustomImageRevision>[] = [
    {
      id: "revision",
      header: t("customImages:fields.revision"),
      cell: ({ row }) => (
        <div className="flex items-center gap-2">
          <span className="font-mono tabular-nums">
            {t("customImages:revisionN", { n: row.original.revision })}
          </span>
          {image.published_revision === row.original.revision ? (
            <Badge variant="outline">{t("customImages:published")}</Badge>
          ) : null}
        </div>
      ),
    },
    {
      id: "approval",
      header: t("customImages:fields.approval"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-1">
          <StatusBadge kind="imageRevision" status={row.original.approval_status} />
          {row.original.reject_reason ? (
            <span className="line-clamp-2 text-xs text-muted-foreground">
              {t("customImages:review.reason", { reason: row.original.reject_reason })}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "hash",
      header: t("customImages:fields.specHash"),
      meta: { label: t("customImages:fields.specHash") },
      cell: ({ row }) => (
        <span className="font-mono text-muted-foreground" title={row.original.spec_hash}>
          {row.original.spec_hash.slice(0, 12)}
        </span>
      ),
    },
    {
      id: "created",
      header: t("customImages:fields.createdAt"),
      meta: { label: t("customImages:fields.createdAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
    {
      id: "reviewed",
      header: t("customImages:fields.reviewedAt"),
      meta: { label: t("customImages:fields.reviewedAt") },
      cell: ({ row }) => (
        <span className="text-muted-foreground tabular-nums">
          {row.original.reviewed_at ? formatDateTime(row.original.reviewed_at) : "—"}
        </span>
      ),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">{t("common:table.actions")}</span>,
      cell: ({ row }) => {
        const r = row.original;
        return (
          <div className="flex justify-end gap-1">
            <Button variant="ghost" size="sm" onClick={() => setViewing(r)}>
              {t("customImages:view")}
            </Button>
            {canApprove && r.approval_status === "pending" ? (
              <>
                <Button variant="outline" size="sm" onClick={() => setApproving(r)}>
                  {t("customImages:review.approve")}
                </Button>
                <Button variant="outline" size="sm" onClick={() => setRejecting(r)}>
                  {t("customImages:review.reject")}
                </Button>
              </>
            ) : null}
            {canManage && r.approval_status !== "rejected" ? (
              <Button variant="ghost" size="sm" onClick={() => onBuild(r.revision)}>
                {t("customImages:build.action")}
              </Button>
            ) : null}
            {canManage &&
            revisionPublishable(r) &&
            (image.published_revision !== r.revision || image.status === "deprecated") ? (
              <Button variant="outline" size="sm" onClick={() => setPublishing(r.revision)}>
                {t("customImages:publish.action")}
              </Button>
            ) : null}
          </div>
        );
      },
    },
  ];

  return (
    <div className="flex flex-col gap-6">
      {canViewBuilds ? <PublishedBuildsCard tenant={tenant} image={image} /> : null}
      <DataTable
        columns={columns}
        data={rows}
        isPending={query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => String(r.revision)}
        defaultHidden={["reviewed"]}
        empty={{ icon: HistoryIcon, title: t("customImages:emptyRevisions") }}
      />
      {viewing ? <RevisionDialog revision={viewing} onClose={() => setViewing(null)} /> : null}
      <ConfirmDialog
        open={approving !== null}
        onOpenChange={(o) => !o && setApproving(null)}
        title={t("customImages:review.approveTitle", { n: approving?.revision ?? 0 })}
        description={t("customImages:review.approveDescription", { name: image.name })}
        confirmLabel={t("customImages:review.approve")}
        onConfirm={() => (approving ? approve.mutateAsync(approving) : Promise.resolve())}
      />
      {rejecting ? (
        <RejectDialog
          tenant={tenant}
          image={image}
          revision={rejecting}
          onClose={() => setRejecting(null)}
        />
      ) : null}
      <PublishRevisionDialog
        tenant={tenant}
        image={image}
        revision={publishing}
        onClose={() => setPublishing(null)}
      />
    </div>
  );
}

const DOCKERFILE_LINE_HEIGHT = 20;
const DOCKERFILE_VIEWPORT_HEIGHT = 384;
const DOCKERFILE_VIRTUAL_THRESHOLD = 100;

function DockerfileViewer({ dockerfile }: { dockerfile: string }) {
  const lines = dockerfile ? dockerfile.split("\n") : [];
  const {
    range,
    ref: scroller,
    enabled,
  } = useRowWindow<HTMLPreElement>(
    lines.length,
    DOCKERFILE_LINE_HEIGHT,
    DOCKERFILE_VIEWPORT_HEIGHT,
    DOCKERFILE_VIRTUAL_THRESHOLD,
  );
  if (!enabled) {
    return (
      <pre className="overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre">
        {dockerfile}
      </pre>
    );
  }
  return (
    <pre
      ref={scroller}
      tabIndex={0}
      className="max-h-96 overflow-auto rounded-md bg-muted p-3 font-mono text-xs leading-5 whitespace-pre"
    >
      {range.topSpacer > 0 ? <div aria-hidden="true" style={{ height: range.topSpacer }} /> : null}
      <div>{lines.slice(range.startIndex, range.endIndex).join("\n")}</div>
      {range.bottomSpacer > 0 ? (
        <div aria-hidden="true" style={{ height: range.bottomSpacer }} />
      ) : null}
    </pre>
  );
}

type RevisionDialogProps = { revision: CustomImageRevision; onClose: () => void };

function RevisionDialog({ revision: r, onClose }: RevisionDialogProps) {
  const { t } = useTranslation(["customImages", "common"]);
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>{t("customImages:revisionTitle", { n: r.revision })}</DialogTitle>
          <DialogDescription className="font-mono break-all">{r.spec_hash}</DialogDescription>
        </DialogHeader>
        <div className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto">
          <SpecSummary spec={r.spec} />
          <section
            className="flex flex-col gap-1"
            aria-label={t("customImages:preview.dockerfile")}
          >
            <div className="flex items-center justify-between gap-2">
              <h3 className="text-xs font-medium text-muted-foreground">
                {t("customImages:preview.dockerfile")}
              </h3>
              {r.dockerfile ? (
                <CopyButton
                  value={r.dockerfile}
                  label={t("customImages:preview.dockerfile")}
                  showLabel
                  variant="outline"
                  size="xs"
                />
              ) : null}
            </div>
            <DockerfileViewer dockerfile={r.dockerfile} />
          </section>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t("common:actions.close")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

type RejectDialogProps = {
  tenant: string;
  image: CustomImage;
  revision: CustomImageRevision;
  onClose: () => void;
};

function RejectDialog({ tenant, image, revision, onClose }: RejectDialogProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({
    reason: z
      .string()
      .trim()
      .min(1, t("customImages:validation.reason"))
      .max(500, t("customImages:validation.reason")),
  });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({ resolver: zodResolver(schema), defaultValues: { reason: "" } });
  const reject = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.rejectRevision({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id, revision: revision.revision },
        body: { reason: v.reason },
      }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: (r) => t("customImages:review.rejected", { n: r.revision }),
    toastError: false,
    onSuccess: onClose,
  });
  const reasonError = form.formState.errors.reason;
  return (
    <Dialog open onOpenChange={(o) => !o && !reject.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {t("customImages:review.rejectTitle", { n: revision.revision })}
          </DialogTitle>
          <DialogDescription>
            {t("customImages:review.rejectDescription", { name: image.name })}
          </DialogDescription>
        </DialogHeader>
        <form
          noValidate
          onSubmit={form.handleSubmit((v) => {
            setError(null);
            reject.mutate(v, { onError: setError });
          })}
        >
          <FieldGroup>
            {error ? (
              <ErrorAlert error={error} message={imageErrorMessage(error, "review")} />
            ) : null}
            <Field data-invalid={Boolean(reasonError)}>
              <FieldLabel htmlFor="cim-reject-reason">
                {t("customImages:review.reasonLabel")}
              </FieldLabel>
              <Textarea
                id="cim-reject-reason"
                autoFocus
                rows={3}
                aria-invalid={Boolean(reasonError)}
                {...form.register("reason")}
              />
              <FieldError errors={[reasonError]} />
            </Field>
          </FieldGroup>
          <DialogFooter className="mt-6">
            <Button type="button" variant="outline" disabled={reject.isPending} onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" variant="destructive" disabled={reject.isPending}>
              {reject.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("customImages:review.reject")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
