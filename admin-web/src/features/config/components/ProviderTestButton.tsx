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

type ProviderTestButtonProps = { tenant: string; provider: Provider; invalidate?: QueryKey[] };

/** 失败的连通性测试也返回 200（仅含分类与耗时），分类文案与模型网关连接测试共用。 */
export function ProviderTestButton({ tenant, provider, invalidate }: ProviderTestButtonProps) {
  const { t } = useTranslation(["config", "modelGateway"]);
  const test = useApiMutation({
    mutationFn: () =>
      api.modelProviders.test({
        path: { provider: provider.id },
        headers: { "X-OpenGent-Tenant": tenant },
      }),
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
