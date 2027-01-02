import { zodResolver } from "@hookform/resolvers/zod";
import { useBlocker } from "@tanstack/react-router";
import { memo, useState } from "react";
import { type Control, FormProvider, useForm, useFormState, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import {
  type CustomImage,
  customImageKeys,
  type CustomImageSpec,
} from "~/features/custom-images/api";
import { SpecErrorAlert } from "~/features/custom-images/components/SpecErrorAlert";
import { SpecFields } from "~/features/custom-images/components/SpecFields";
import { SpecPreview } from "~/features/custom-images/components/SpecPreview";
import {
  fromSpec,
  type SpecFormValues,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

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

type RevisionEditorProps = {
  tenant: string;
  image: CustomImage;
  initialSpec?: CustomImageSpec;
  onDone: () => void;
};

export function RevisionEditor({ tenant, image, initialSpec, onDone }: RevisionEditorProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const [error, setError] = useState<unknown>(null);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [initial] = useState(() => fromSpec(initialSpec));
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
    invalidateFilters: () => [
      { queryKey: customImageKeys.detail(tenant, image.id), exact: true },
      { queryKey: customImageKeys.revisions(tenant, image.id) },
      { queryKey: customImageKeys.lists(tenant) },
    ],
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
