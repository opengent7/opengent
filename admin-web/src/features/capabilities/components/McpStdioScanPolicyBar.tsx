import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ShieldAlertIcon, ShieldCheckIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Badge } from "~/components/ui/badge";
import { Card, CardContent } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { useCan } from "~/features/access/useCan";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type McpStdioScanHighAction = NonNullable<
  components["schemas"]["TenantSecurityPolicy"]["mcp_stdio_scan_high_action"]
>;

export function McpStdioScanPolicyBar({ tenant }: { tenant: string }) {
  const { t } = useTranslation(["capabilities"]);
  const canEdit = useCan("settings.view");
  const query = useQuery(tenantQuery(tenant));

  const save = useApiMutation({
    mutationFn: (action: McpStdioScanHighAction) => {
      const current = query.data;
      if (!current) throw new Error("tenant not loaded");
      const { platform_model_gateway_d129: _, ...policy } = current.security_policy;
      return api.tenants.setSecurityPolicy({
        path: { tenant: current.slug },
        body: {
          ...policy,
          mcp_stdio_scan_high_action: action,
        },
      });
    },
    invalidate: [tenantKeys.detail(tenant)],
    success: t("capabilities:scan.mcpPolicy.saved"),
  });

  if (query.isPending || !query.data) return null;

  const action: McpStdioScanHighAction =
    query.data.security_policy.mcp_stdio_scan_high_action === "block" ? "block" : "warn";
  const blocking = action === "block";

  return (
    <Card size="sm">
      <CardContent className="flex flex-wrap items-center justify-between gap-4 py-3">
        <div className="flex min-w-0 items-start gap-2.5">
          {blocking ? (
            <ShieldCheckIcon className="mt-0.5 size-4 shrink-0 text-primary" />
          ) : (
            <ShieldAlertIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
          )}
          <div className="flex min-w-0 flex-col gap-0.5">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm font-medium">{t("capabilities:scan.mcpPolicy.title")}</span>
              <Badge variant={blocking ? "secondary" : "outline"} className="text-xs">
                {t(`capabilities:scan.mcpPolicy.options.${action}`)}
              </Badge>
            </div>
            <p className="text-xs text-muted-foreground">
              {blocking
                ? t("capabilities:scan.mcpPolicy.blockDescription")
                : t("capabilities:scan.mcpPolicy.warnDescription")}
            </p>
          </div>
        </div>
        {canEdit ? (
          <div className="flex items-center gap-2">
            {save.isPending ? <Spinner /> : null}
            <div className="w-56">
              <OptionSelect
                label={t("capabilities:scan.mcpPolicy.title")}
                value={action}
                disabled={save.isPending}
                options={[
                  { value: "warn", label: t("capabilities:scan.mcpPolicy.options.warn") },
                  { value: "block", label: t("capabilities:scan.mcpPolicy.options.block") },
                ]}
                onChange={(v) => {
                  if ((v === "warn" || v === "block") && v !== action) {
                    save.mutate(v);
                  }
                }}
              />
            </div>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}
