import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { InfoIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { imageBuildSettingsQuery, platformKeys } from "~/features/platform/api";
import {
  ImageBuildPolicyFloorCard,
  ImageBuildResourcesCard,
} from "~/features/platform/components/ImageBuildSwitchCards";
import {
  type ImageBuildSettingsForm,
  imageBuildSettingsErrors,
  switchRangeErrors,
  withSwitchDefaults,
} from "~/features/platform/imageBuild";
import { tenantKeys } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Settings = components["schemas"]["ImageBuildSettings"];

export function ImageBuildSettings() {
  const { t } = useTranslation(["platform"]);
  const query = useQuery(imageBuildSettingsQuery());
  return (
    <div className="flex flex-col gap-6">
      <Alert>
        <InfoIcon />
        <AlertTitle>{t("platform:imageBuild.deploymentTitle")}</AlertTitle>
        <AlertDescription>{t("platform:imageBuild.deployment")}</AlertDescription>
      </Alert>
      {query.isPending ? (
        <Skeleton className="h-96" aria-busy="true" />
      ) : query.isError ? (
        <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <SettingsForm key={JSON.stringify(query.data)} settings={query.data} />
      )}
    </div>
  );
}

function SettingsForm({ settings }: { settings: Settings }) {
  const { t } = useTranslation(["platform", "settings", "common"]);
  const saved = withSwitchDefaults(settings);
  const [v, setV] = useState<ImageBuildSettingsForm>(saved);
  const errors = imageBuildSettingsErrors(v);
  const rangeErrors = switchRangeErrors(v);
  const invalid = Object.keys(errors).length > 0 || Object.keys(rangeErrors).length > 0;
  const dirty = JSON.stringify(v) !== JSON.stringify(saved);
  const save = useApiMutation({
    mutationFn: () => api.platform.updateImageBuildSettings({ body: v }),
    invalidate: [platformKeys.imageBuild()],
    invalidateFilters: () => [
      {
        queryKey: tenantKeys.root,
        predicate: ({ queryKey }) => queryKey[2] === "custom-images" || queryKey[2] === "detail",
      },
    ],
    success: t("settings:saved"),
    toastError: false,
  });

  const handleReset = () => {
    setV(saved);
    save.reset();
  };

  return (
    <div className="flex flex-col gap-6">
      <ImageBuildPolicyFloorCard value={v} rangeErrors={rangeErrors} onChange={setV} />
      <ImageBuildResourcesCard
        value={v}
        limitErrors={errors}
        rangeErrors={rangeErrors}
        onChange={setV}
      />
      <div className="sticky bottom-0 z-10 flex flex-col gap-3 rounded-xl bg-card px-5 py-3 shadow-xs ring-1 ring-border">
        {save.error ? <ErrorAlert error={save.error} /> : null}
        <div className="flex justify-end gap-2">
          {dirty ? (
            <Button type="button" variant="outline" disabled={save.isPending} onClick={handleReset}>
              {t("platform:discard")}
            </Button>
          ) : null}
          <Button disabled={!dirty || invalid || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        </div>
      </div>
    </div>
  );
}
