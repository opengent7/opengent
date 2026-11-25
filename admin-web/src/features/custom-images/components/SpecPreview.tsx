import { useQuery } from "@tanstack/react-query";
import { CircleAlertIcon, CircleCheckIcon } from "lucide-react";
import { useTranslation } from "react-i18next";

import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription, AlertTitle } from "~/components/ui/alert";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { type CustomImageSpec, renderQuery } from "~/features/custom-images/api";
import { imageErrorMessage } from "~/features/custom-images/errors";
import { useDebouncedValue } from "~/hooks/useDebouncedValue";

type SpecPreviewProps = { tenant: string; spec: CustomImageSpec };

/**
 * 只读的渲染预览（`renderCustomImageSpec`，不保存）：输入停顿后校验规范并显示平台渲染的 Dockerfile 与环境变量脚本；
 * 规范有违规时按位置列出（违规说明由服务端给出）。
 */
export function SpecPreview({ tenant, spec }: SpecPreviewProps) {
  const { t } = useTranslation("customImages");
  // 按内容去抖：表单每次渲染都会产生新对象，用 JSON 比较内容是否变化。
  const specJSON = useDebouncedValue(JSON.stringify(spec), 400);
  const query = useQuery({
    ...renderQuery(tenant, JSON.parse(specJSON) as CustomImageSpec),
    placeholderData: (prev) => prev,
  });
  const result = query.data;
  return (
    <Card className="xl:sticky xl:top-20">
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          {t("preview.title")}
          {query.isFetching ? (
            <Spinner className="size-3.5" aria-label={t("preview.rendering")} />
          ) : null}
        </CardTitle>
        <CardDescription>{t("preview.description")}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {query.isPending ? (
          <Skeleton className="h-48" />
        ) : query.isError ? (
          <ErrorAlert error={query.error} message={imageErrorMessage(query.error, "render")} />
        ) : result ? (
          <>
            {result.valid ? (
              <Alert>
                <CircleCheckIcon />
                <AlertTitle>{t("preview.valid")}</AlertTitle>
                <AlertDescription>
                  <span className="font-mono text-xs break-all">{result.spec_hash}</span>
                </AlertDescription>
              </Alert>
            ) : (
              <Alert variant="destructive">
                <CircleAlertIcon />
                <AlertTitle>{t("preview.invalid", { count: result.violations.length })}</AlertTitle>
                <AlertDescription>
                  <ul className="flex flex-col gap-1" aria-label={t("preview.violations")}>
                    {result.violations.map((v) => (
                      <li key={`${v.field}:${v.message}`} className="flex flex-wrap gap-x-2">
                        <span className="font-mono">{v.field}</span>
                        <span>{v.message}</span>
                      </li>
                    ))}
                  </ul>
                </AlertDescription>
              </Alert>
            )}
            {result.dockerfile ? (
              <section className="flex flex-col gap-1" aria-label={t("preview.dockerfile")}>
                <h3 className="text-xs font-medium text-muted-foreground">
                  {t("preview.dockerfile")}
                </h3>
                <pre className="max-h-[28rem] overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre">
                  {result.dockerfile}
                </pre>
              </section>
            ) : null}
            {result.profile_script ? (
              <section className="flex flex-col gap-1" aria-label={t("preview.profileScript")}>
                <h3 className="text-xs font-medium text-muted-foreground">
                  {t("preview.profileScript")}
                </h3>
                <pre className="max-h-48 overflow-auto rounded-md bg-muted p-3 font-mono text-xs/relaxed whitespace-pre">
                  {result.profile_script}
                </pre>
              </section>
            ) : null}
          </>
        ) : null}
      </CardContent>
    </Card>
  );
}
