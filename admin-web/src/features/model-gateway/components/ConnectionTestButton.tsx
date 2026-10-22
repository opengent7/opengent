import { ActivityIcon, CircleCheckIcon, CircleXIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import type { ConnectionTestResult, GatewayProvider } from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatDateTime } from "~/lib/format";

type ConnectionTestButtonProps = {
  provider: GatewayProvider;
  variant?: "ghost" | "outline";
  /** 在按钮旁显示最近一次结果（详情页）；列表中只用提示。 */
  showResult?: boolean;
};

/**
 * 测试连接（`:test`）：经 Gateway 调用插件的 ValidateConnection 与 Health。结果只有分类与耗时（不含上游正文与凭据），
 * 失败的测试也是正常响应，用错误样式的提示与分类文案展示；部署未开启模型网关或 Gateway 不可达时按错误码提示。
 */
export function ConnectionTestButton({
  provider,
  variant = "outline",
  showResult = false,
}: ConnectionTestButtonProps) {
  const { t } = useTranslation("modelGateway");
  const [result, setResult] = useState<ConnectionTestResult | null>(null);
  const test = useApiMutation({
    mutationFn: () => api.modelGateway.testProvider({ path: { provider: provider.id } }),
    error: (err) => gatewayErrorMessage(err, "providerTest"),
    onSuccess: (r) => {
      setResult(r);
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
      {showResult && result ? <ConnectionTestResultText result={result} /> : null}
    </div>
  );
}

type ConnectionTestResultTextProps = { result: ConnectionTestResult };

/** 结果用图标 + 文案表达（不只靠颜色，AGENTS.md §4.3）。 */
function ConnectionTestResultText({ result }: ConnectionTestResultTextProps) {
  const { t } = useTranslation("modelGateway");
  const time = t("connectionTest.checkedAt", { time: formatDateTime(result.checked_at) });
  return (
    <span
      className="flex items-center gap-1 text-xs text-muted-foreground"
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
