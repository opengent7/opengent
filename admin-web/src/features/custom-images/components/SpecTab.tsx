import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { PencilIcon } from "lucide-react";
import { useState } from "react";
import { FormProvider, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { z } from "zod";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { type CustomImage, customImageKeys, revisionsQuery } from "~/features/custom-images/api";
import { SpecErrorAlert } from "~/features/custom-images/components/SpecErrorAlert";
import { SpecFields } from "~/features/custom-images/components/SpecFields";
import { SpecPreview } from "~/features/custom-images/components/SpecPreview";
import { SpecSummary } from "~/features/custom-images/components/SpecSummary";
import { imageErrorMessage } from "~/features/custom-images/errors";
import {
  fromSpec,
  type SpecFormValues,
  specFormSchema,
  toSpec,
} from "~/features/custom-images/schema";
import { useApiMutation } from "~/hooks/useApiMutation";

type SpecTabProps = { tenant: string; image: CustomImage; canManage: boolean };

/**
 * 规范标签页：显示最新修订的规范与平台渲染的 Dockerfile；能管理该镜像的角色可以以最新修订为起点编辑，保存为新修订
 * （修订不可变；项目自用镜像的新修订需要租户管理员审批）。
 */
export function SpecTab({ tenant, image, canManage }: SpecTabProps) {
  const { t } = useTranslation("customImages");
  const revisions = useQuery(revisionsQuery(tenant, image.id));
  const [editing, setEditing] = useState(false);
  if (revisions.isPending) return <Skeleton className="h-64" />;
  if (revisions.isError) return <ErrorAlert error={revisions.error} />;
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
        <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
          <div className="flex flex-col gap-1">
            <CardTitle className="flex items-center gap-2">
              {latest ? t("revisionTitle", { n: latest.revision }) : t("specTitle")}
              {latest ? <StatusBadge kind="imageRevision" status={latest.approval_status} /> : null}
            </CardTitle>
            <CardDescription>{t("specViewHelp")}</CardDescription>
          </div>
          {canManage ? (
            <Button size="sm" variant="outline" onClick={() => setEditing(true)}>
              <PencilIcon data-icon="inline-start" />
              {t("editSpec")}
            </Button>
          ) : null}
        </CardHeader>
        <CardContent>{latest ? <SpecSummary spec={latest.spec} /> : null}</CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle>{t("preview.dockerfile")}</CardTitle>
          <CardDescription>{t("dockerfileReadOnly")}</CardDescription>
        </CardHeader>
        <CardContent>
          <pre
            aria-label={t("preview.dockerfile")}
            className="max-h-[32rem] overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre"
          >
            {latest?.dockerfile}
          </pre>
          {latest ? (
            <p className="mt-2 font-mono text-xs break-all text-muted-foreground">
              {latest.spec_hash}
            </p>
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

function RevisionEditor({ tenant, image, initial, onDone }: RevisionEditorProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const [error, setError] = useState<unknown>(null);
  const schema = z.object({ spec: specFormSchema() });
  type Values = z.infer<typeof schema>;
  const form = useForm<Values>({ resolver: zodResolver(schema), defaultValues: { spec: initial } });
  const specValues = useWatch({ control: form.control, name: "spec" }) as SpecFormValues;
  const save = useApiMutation({
    mutationFn: (v: Values) =>
      api.customImages.createRevision({
        path: { custom_image: image.id },
        body: { spec: toSpec(v.spec) },
      }),
    invalidate: [customImageKeys.detail(tenant, image.id), customImageKeys.lists(tenant)],
    success: (r) =>
      r.approval_status === "pending"
        ? t("customImages:revisionCreatedPending", { n: r.revision })
        : t("customImages:revisionCreated", { n: r.revision }),
    error: (err) => imageErrorMessage(err, "revision"),
    onSuccess: onDone,
  });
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
              <CardDescription>
                {image.scope === "project"
                  ? t("customImages:newRevisionHelpProject")
                  : t("customImages:newRevisionHelp")}
              </CardDescription>
            </CardHeader>
            <CardContent>
              <SpecFields />
            </CardContent>
          </Card>
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" disabled={save.isPending} onClick={onDone}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("customImages:saveRevision")}
            </Button>
          </div>
        </div>
        <div className="min-w-0">
          <SpecPreview tenant={tenant} spec={toSpec(specValues)} />
        </div>
      </form>
    </FormProvider>
  );
}
