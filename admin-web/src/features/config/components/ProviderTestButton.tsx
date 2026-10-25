import type { components } from "@opengent/sdk";
import type { QueryKey } from "@tanstack/react-query";
import { ActivityIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { useApiMutation } from "~/hooks/useApiMutation";

type Provider = components["schemas"]["ModelProvider"];

/** invalidate 是测试后要刷新的查询（开启"记住测试结果"时列表中的状态，第 233 项）。 */
type ProviderTestButtonProps = { provider: Provider; invalidate?: QueryKey[] };

/**
 * 测试模型供应商连通性（`:test`，需求文档 §10.2.9）：经 Gateway 以真实 Key 请求一次模型列表。结果只有分类与耗时，失败的测试
 * 也是正常响应，用错误样式的提示与分类文案展示（分类文案与模型网关连接测试共用）；Gateway 未配置或不可达时按错误码提示。
 */
export function ProviderTestButton({ provider, invalidate }: ProviderTestButtonProps) {
  const { t } = useTranslation(["config", "modelGateway"]);
  const test = useApiMutation({
    mutationFn: () => api.modelProviders.test({ path: { provider: provider.id } }),
    invalidate,
    onSuccess: (r) => {
      toast.add({
        type: r.ok ? "success" : "error",
        title: t(r.ok ? "config:providers.test.ok" : "config:providers.test.failed", {
          name: provider.name,
        }),
        description: r.ok
          ? t("modelGateway:connectionTest.latency", { ms: r.latency_ms })
          : t(`modelGateway:connectionTest.classes.${r.error_class ?? "internal"}`),
      });
    },
  });
  return (
    <Button variant="ghost" size="sm" disabled={test.isPending} onClick={() => test.mutate()}>
      {test.isPending ? (
        <Spinner data-icon="inline-start" />
      ) : (
        <ActivityIcon data-icon="inline-start" />
      )}
      {t("config:providers.test.button")}
    </Button>
  );
}
