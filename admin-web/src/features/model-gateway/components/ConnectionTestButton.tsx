import { ActivityIcon, CircleCheckIcon, CircleXIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import type { ConnectionTestResult, GatewayProvider } from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type ConnectionTestButtonProps = {
  tenant: string;
  provider: GatewayProvider;
  variant?: "ghost" | "outline";
  showResult?: boolean;
};

export function ConnectionTestButton({
  tenant,
  provider,
  variant = "outline",
  showResult = false,
}: ConnectionTestButtonProps) {
  const { t } = useTranslation("modelGateway");
  const [result, setResult] = useState<{ providerId: string; data: ConnectionTestResult } | null>(
    null,
  );
  const activeResult = result?.providerId === provider.id ? result.data : null;
  const test = useApiMutation({
    mutationFn: () =>
      api.modelGateway.testProvider({
        path: { provider: provider.id },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
    error: (err) => gatewayErrorMessage(err, "providerTest"),
    onSuccess: (r) => {
      setResult({ providerId: provider.id, data: r });
      toast.add({
        type: r.ok ? "success" : "error",
        title: t(r.ok ? "connectionTest.ok" : "connectionTest.failed", { name: provider.name }),
        description: r.ok
          ? t("connectionTest.latency", { ms: r.latency_ms })
          : t(`connectionTest.classes.${r.error_class ?? "internal"}`),
      });
    },
  });
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button variant={variant} size="sm" disabled={test.isPending} onClick={() => test.mutate()}>
        {test.isPending ? (
          <Spinner data-icon="inline-start" />
        ) : (
          <ActivityIcon data-icon="inline-start" />
        )}
        {t("connectionTest.button")}
      </Button>
      {showResult && activeResult ? <ConnectionTestResultText result={activeResult} /> : null}
    </div>
  );
}

type ConnectionTestResultTextProps = { result: ConnectionTestResult };

function ConnectionTestResultText({ result }: ConnectionTestResultTextProps) {
  const { t } = useTranslation("modelGateway");
  const { formatDateTime } = useTimeZoneFormats();
  const time = t("connectionTest.checkedAt", { time: formatDateTime(result.checked_at) });
  return (
    <span
      className="flex items-center gap-1.5 text-xs text-muted-foreground"
      data-testid="connection-test-result"
      role="status"
    >
      {result.ok ? (
        <CircleCheckIcon className="size-3.5 text-success-foreground" aria-hidden />
      ) : (
        <CircleXIcon className="size-3.5 text-destructive" aria-hidden />
      )}
      <span className={result.ok ? undefined : "text-destructive"}>
        {result.ok
          ? t("connectionTest.resultOk", { ms: result.latency_ms })
          : t(`connectionTest.classes.${result.error_class ?? "internal"}`)}
      </span>
      <span>{time}</span>
    </span>
  );
}
