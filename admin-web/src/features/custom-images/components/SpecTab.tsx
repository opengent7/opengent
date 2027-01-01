import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { useBlocker } from "@tanstack/react-router";
import { PencilIcon } from "~/components/icons";
import { memo, useState } from "react";
import { type Control, FormProvider, useForm, useFormState, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardAction,
  CardContent,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { type CustomImage, customImageKeys, revisionsQuery } from "~/features/custom-images/api";
import { SpecErrorAlert } from "~/features/custom-images/components/SpecErrorAlert";
import { SpecFields } from "~/features/custom-images/components/SpecFields";
import { SpecPreview } from "~/features/custom-images/components/SpecPreview";
import { SpecSummary } from "~/features/custom-images/components/SpecSummary";
import {
  fromSpec,
  type SpecFormValues,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type SpecTabProps = { tenant: string; image: CustomImage; canManage: boolean };

export function SpecTab({ tenant, image, canManage }: SpecTabProps) {
  const { t } = useTranslation("customImages");
  const revisions = useQuery(revisionsQuery(tenant, image.id));
  const [editing, setEditing] = useState(false);
  if (revisions.isPending) return <Skeleton className="h-64" />;
  if (revisions.isError)
    return <ErrorAlert error={revisions.error} onRetry={() => void revisions.refetch()} />;
  const latest = revisions.data.items.reduce<(typeof revisions.data.items)[number] | undefined>(
    (best, r) => (!best || r.revision > best.revision ? r : best),
    undefined,
  );
  if (editing) {
    return (
      <RevisionEditor
        tenant={tenant}
        image={image}
        initial={fromSpec(latest?.spec)}
        onDone={() => setEditing(false)}
      />
    );
  }
  return (
    <div className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,32rem)]">
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            {latest ? t("revisionTitle", { n: latest.revision }) : t("specTitle")}
            {latest ? <StatusBadge kind="imageRevision" status={latest.approval_status} /> : null}
          </CardTitle>
          {canManage ? (
            <CardAction>
              <Button size="sm" variant="outline" onClick={() => setEditing(true)}>
                <PencilIcon data-icon="inline-start" />
                {t("editSpec")}
              </Button>
            </CardAction>
          ) : null}
        </CardHeader>
        <CardContent>{latest ? <SpecSummary spec={latest.spec} /> : null}</CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("preview.dockerfile")}</CardTitle>
          {latest?.dockerfile ? (
            <CardAction>
              <CopyButton
                value={latest.dockerfile}
                label={t("preview.dockerfile")}
                showLabel
                variant="outline"
                size="xs"
              />
            </CardAction>
          ) : null}
        </CardHeader>
        <CardContent>
          <pre
            aria-label={t("preview.dockerfile")}
            className="max-h-[32rem] overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre"
          >
            {latest?.dockerfile}
          </pre>
          {latest ? (
            <div className="mt-2 flex items-center gap-1.5">
              <p className="font-mono text-xs break-all text-muted-foreground">
                {latest.spec_hash}
              </p>
              <CopyButton value={latest.spec_hash} label="spec_hash" />
            </div>
          ) : null}
        </CardContent>
      </Card>
    </div>
  );
}

type RevisionEditorProps = {
  tenant: string;
  image: CustomImage;
  initial: SpecFormValues;
  onDone: () => void;
};

const REVISION_SCHEMA = z.object({ spec: specFormSchema() });
type RevisionValues = z.infer<typeof REVISION_SCHEMA>;

const DebouncedSpecPreview = memo(function DebouncedSpecPreview({
  tenant,
  values,
}: {
  tenant: string;
  values: SpecFormValues;
}) {
  return <SpecPreview tenant={tenant} spec={toSpec(values)} debounceMs={0} />;
});

function LiveSpecPreview({
  tenant,
  control,
}: {
  tenant: string;
  control: Control<RevisionValues>;
}) {
  const specValues = useWatch({ control, name: "spec" }) as SpecFormValues;
  const debouncedValues = useDebouncedValue(specValues, 400);
  return <DebouncedSpecPreview tenant={tenant} values={debouncedValues} />;
}

function RevisionEditor({ tenant, image, initial, onDone }: RevisionEditorProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const [error, setError] = useState<unknown>(null);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const form = useForm<RevisionValues>({
    resolver: zodResolver(REVISION_SCHEMA),
    defaultValues: { spec: initial },
  });
  const { isDirty } = useFormState({ control: form.control });
  const save = useApiMutation({
    mutationFn: (v: RevisionValues) =>
      api.customImages.createRevision({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { custom_image: image.id },
        body: { spec: toSpec(v.spec) },
      }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: (r) =>
      r.approval_status === "pending"
        ? t("customImages:revisionCreatedPending", { n: r.revision })
        : t("customImages:revisionCreated", { n: r.revision }),
    toastError: false,
    onSuccess: () => {
      form.reset(form.getValues());
      onDone();
    },
  });
  const blocker = useBlocker({
    shouldBlockFn: () => isDirty && !save.isPending,
    enableBeforeUnload: isDirty,
    withResolver: true,
  });
  const requestCancel = () => {
    if (save.isPending) return;
    if (isDirty) {
      setConfirmCancel(true);
      return;
    }
    onDone();
  };
  return (
    <FormProvider {...form}>
      <form
        noValidate
        className="grid gap-6 xl:grid-cols-[minmax(0,1fr)_minmax(0,32rem)]"
        onSubmit={form.handleSubmit((v) => {
          setError(null);
          save.mutate(v, { onError: setError });
        })}
      >
        <div className="flex min-w-0 flex-col gap-6">
          {error ? <SpecErrorAlert error={error} context="revision" /> : null}
          <Card>
            <CardHeader>
              <CardTitle>{t("customImages:newRevision")}</CardTitle>
            </CardHeader>
            <CardContent>
              <SpecFields />
            </CardContent>
            <CardFooter className="justify-end gap-2">
              <Button
                type="button"
                variant="outline"
                disabled={save.isPending}
                onClick={requestCancel}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={!isDirty || save.isPending}>
                {save.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("customImages:saveRevision")}
              </Button>
            </CardFooter>
          </Card>
        </div>
        <div className="min-w-0">
          <LiveSpecPreview tenant={tenant} control={form.control} />
        </div>
      </form>
      <ConfirmDialog
        open={confirmCancel || blocker.status === "blocked"}
        onOpenChange={(open) => {
          if (!open) {
            setConfirmCancel(false);
            blocker.reset?.();
          }
        }}
        title={t("common:unsavedChanges.title")}
        description={t("common:unsavedChanges.description")}
        confirmLabel={t("common:unsavedChanges.discard")}
        destructive
        onConfirm={async () => {
          const wasBlocked = blocker.status === "blocked";
          setConfirmCancel(false);
          if (wasBlocked) blocker.proceed?.();
          else onDone();
        }}
      />
    </FormProvider>
  );
}
