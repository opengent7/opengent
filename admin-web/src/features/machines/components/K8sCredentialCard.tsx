import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { maskSecretLast4 } from "~/lib/format";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import {
  K8sCheckResult,
  K8sCredentialForm,
} from "~/features/machines/components/K8sCredentialForm";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type K8sCredentialCardProps = { tenant: string; targetId: string };

export function K8sCredentialCard({ tenant, targetId }: K8sCredentialCardProps) {
  const { t } = useTranslation(["machines", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const key = [...machineKeys.target(tenant, targetId), "k8s-credential"] as const;
  const query = useQuery({
    queryKey: key,
    queryFn: ({ signal }) =>
      api.targets.getK8sCredential({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        signal,
      }),
    retry: (n, err) => !isApiError(err, "NOT_FOUND") && n < 2,
  });
  const [replacing, setReplacing] = useState(false);
  const verify = useApiMutation({
    mutationFn: () =>
      api.targets.verifyK8sCredential({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
      }),
    invalidate: [
      machineKeys.target(tenant, targetId),
      machineKeys.targetLists(tenant),
      machineKeys.allNodes(tenant),
    ],
    success: t("machines:k8sApi.verified"),
  });
  const missing = query.isError && isApiError(query.error, "NOT_FOUND");

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("machines:k8sApi.title")}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {query.isPending ? (
          <Skeleton className="h-16" />
        ) : missing || replacing ? (
          <K8sCredentialForm
            tenant={tenant}
            targetId={targetId}
            onSaved={() => {
              setReplacing(false);
              void query.refetch();
            }}
            onCancel={missing ? undefined : () => setReplacing(false)}
          />
        ) : query.isError ? (
          <ErrorAlert error={query.error} />
        ) : (
          <>
            <dl className="grid grid-cols-[8rem_1fr] gap-x-4 gap-y-2 text-xs">
              <dt className="text-muted-foreground">{t("machines:k8sApi.apiServer")}</dt>
              <dd className="font-mono break-all">{query.data.api_server}</dd>
              <dt className="text-muted-foreground">{t("machines:k8sApi.token")}</dt>
              <dd className="font-mono text-muted-foreground">
                {maskSecretLast4(query.data.token_last4)}
              </dd>
              <dt className="text-muted-foreground">{t("machines:k8sApi.checkedAt")}</dt>
              <dd className="tabular-nums">{formatDateTime(query.data.check.checked_at)}</dd>
            </dl>
            <K8sCheckResult check={query.data.check} />
            <div className="flex gap-2">
              <Button
                variant="outline"
                size="sm"
                disabled={verify.isPending}
                onClick={() => verify.mutate()}
              >
                {verify.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("machines:k8sApi.verify")}
              </Button>
              <Button variant="ghost" size="sm" onClick={() => setReplacing(true)}>
                {t("machines:k8sApi.replace")}
              </Button>
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
}
