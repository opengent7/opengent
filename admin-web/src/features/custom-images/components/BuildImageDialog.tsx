import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import {
  buildRuntimesQuery,
  type CustomImage,
  type CustomImageBuild,
  customImageKeys,
  revisionsQuery,
} from "~/features/custom-images/api";
import { conflictingBuildId, imageErrorMessage } from "~/features/custom-images/errors";
import { useApiMutation } from "~/hooks/useApiMutation";

/** 缺省值：服务端按"已发布修订，没有时为最新修订"与"平台默认 Runtime 版本"解析。 */
const DEFAULT = "__default__";

type BuildImageDialogProps = {
  tenant: string;
  image: CustomImage;
  /** 预选的修订（从修订列表触发）。 */
  revision?: number;
  onClose: () => void;
  onQueued?: (build: CustomImageBuild) => void;
};

/**
 * 手动构建（`buildCustomImage`，返回 202 与排队中的构建）：选择修订与 Runtime 版本。构建服务未开启（503
 * BUILD_SERVICE_UNAVAILABLE）、本月构建分钟用尽（422 QUOTA_EXCEEDED）、已有进行中的同一构建（409，附链接）时
 * 在对话框内说明原因。
 */
export function BuildImageDialog({
  tenant,
  image,
  revision,
  onClose,
  onQueued,
}: BuildImageDialogProps) {
  const { t } = useTranslation(["customImages", "common"]);
  const revisions = useQuery(revisionsQuery(tenant, image.id));
  const runtimes = useQuery(buildRuntimesQuery(tenant));
  const [rev, setRev] = useState<string>(revision ? String(revision) : DEFAULT);
  const [runtime, setRuntime] = useState<string>(DEFAULT);
  const [error, setError] = useState<unknown>(null);
  const buildable = (revisions.data?.items ?? [])
    .filter((r) => r.approval_status !== "rejected")
    .toSorted((a, b) => b.revision - a.revision);
  const build = useApiMutation({
    mutationFn: () =>
      api.customImages.build({
        path: { custom_image: image.id },
        body: {
          ...(rev !== DEFAULT ? { revision: Number(rev) } : {}),
          ...(runtime !== DEFAULT ? { runtime_version_id: runtime } : {}),
        },
      }),
    invalidate: [customImageKeys.builds(tenant, image.id)],
    success: (b) => t("customImages:build.queued", { n: b.revision }),
    error: (err) => imageErrorMessage(err, "build"),
    onSuccess: (b) => {
      onQueued?.(b);
      onClose();
    },
  });
  const existing = conflictingBuildId(error);
  const defaultRuntime = runtimes.data?.find((r) => r.is_default);

  return (
    <Dialog open onOpenChange={(o) => !o && !build.isPending && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{t("customImages:build.title", { name: image.name })}</DialogTitle>
          <DialogDescription>{t("customImages:build.description")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {error ? (
            <div className="flex flex-col gap-2">
              <ErrorAlert error={error} message={imageErrorMessage(error, "build")} />
              {existing ? (
                <Button
                  variant="link"
                  className="w-fit px-0"
                  nativeButton={false}
                  render={
                    <Link
                      to="/t/$tenantSlug/config/custom-images/builds/$buildId"
                      params={{ tenantSlug: tenant, buildId: existing }}
                    />
                  }
                >
                  {t("customImages:build.openExisting")}
                </Button>
              ) : null}
            </div>
          ) : null}
          <Field>
            <FieldLabel>{t("customImages:fields.revision")}</FieldLabel>
            <OptionSelect
              label={t("customImages:fields.revision")}
              value={rev}
              options={[
                { value: DEFAULT, label: t("customImages:build.defaultRevision") },
                ...buildable.map((r) => ({
                  value: String(r.revision),
                  label: t("customImages:revisionN", { n: r.revision }),
                })),
              ]}
              onChange={setRev}
            />
            <FieldDescription>{t("customImages:build.revisionHelp")}</FieldDescription>
          </Field>
          <Field>
            <FieldLabel>{t("customImages:fields.runtime")}</FieldLabel>
            <OptionSelect
              label={t("customImages:fields.runtime")}
              value={runtime}
              options={[
                {
                  value: DEFAULT,
                  label: defaultRuntime
                    ? t("customImages:build.defaultRuntimeNamed", {
                        version: defaultRuntime.version,
                      })
                    : t("customImages:build.defaultRuntime"),
                },
                ...(runtimes.data ?? []).map((r) => ({ value: r.id, label: r.version })),
              ]}
              onChange={setRuntime}
            />
            <FieldDescription>{t("customImages:build.runtimeHelp")}</FieldDescription>
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={build.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={build.isPending}
            onClick={() => {
              setError(null);
              build.mutate(undefined, { onError: setError });
            }}
          >
            {build.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("customImages:build.submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
