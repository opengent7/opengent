import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { ShieldAlertIcon, ShieldCheckIcon } from "~/components/icons";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Card, CardContent } from "~/components/ui/card";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { useCan } from "~/features/access/useCan";
import { tenantKeys, tenantQuery } from "~/features/tenants/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type TenantSecurityPolicy = components["schemas"]["TenantSecurityPolicy"];
export type ScanPolicyField = "skill_scan_high_action" | "mcp_stdio_scan_high_action";
export type ScanHighAction = NonNullable<TenantSecurityPolicy[ScanPolicyField]>;
export type ScanPolicyI18nPrefix = "scan.policy" | "scan.mcpPolicy";

type ScanPolicyBarProps = {
  tenant: string;
  field: ScanPolicyField;
  i18nPrefix: ScanPolicyI18nPrefix;
};

export function ScanPolicyBar({ tenant, field, i18nPrefix }: ScanPolicyBarProps) {
  const { t } = useTranslation(["capabilities"]);
  const canEdit = useCan("settings.view");
  const query = useQuery(tenantQuery(tenant));

  const save = useApiMutation({
    mutationFn: (action: ScanHighAction) => {
      const current = query.data;
      if (!current) throw new Error("tenant not loaded");
      const { platform_model_gateway_d129: _, ...policy } = current.security_policy;
      return api.tenants.setSecurityPolicy({
        path: { tenant: current.slug },
        body: {
          ...policy,
          [field]: action,
        },
      });
    },
    invalidate: [tenantKeys.detail(tenant)],
    success: t(`capabilities:${i18nPrefix}.saved`),
  });

  if (query.isPending || !query.data) return null;

  const action: ScanHighAction = query.data.security_policy[field] === "block" ? "block" : "warn";
  const blocking = action === "block";

  return (
    <Card size="sm">
      <CardContent className="flex flex-wrap items-center justify-between gap-4">
        <div className="flex min-w-0 items-start gap-2.5">
          {blocking ? (
            <ShieldCheckIcon className="mt-0.5 size-4 shrink-0 text-primary" />
          ) : (
            <ShieldAlertIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
          )}
          <div className="flex min-w-0 flex-col gap-0.5">
            <span className="text-sm font-medium">{t(`capabilities:${i18nPrefix}.title`)}</span>
            <p className="text-xs text-muted-foreground">
              {blocking
                ? t(`capabilities:${i18nPrefix}.blockDescription`)
                : t(`capabilities:${i18nPrefix}.warnDescription`)}
            </p>
          </div>
        </div>
        {canEdit ? (
          <div className="flex items-center gap-2">
            {save.isPending ? <Spinner /> : null}
            <ToggleGroup
              variant="outline"
              size="sm"
              aria-label={t(`capabilities:${i18nPrefix}.title`)}
              value={[action]}
              disabled={save.isPending}
              onValueChange={(vals) => {
                const next = vals[0];
                if ((next === "warn" || next === "block") && next !== action) {
                  save.mutate(next);
                }
              }}
            >
              <ToggleGroupItem value="warn">
                {t(`capabilities:${i18nPrefix}.options.warn`)}
              </ToggleGroupItem>
              <ToggleGroupItem value="block">
                {t(`capabilities:${i18nPrefix}.options.block`)}
              </ToggleGroupItem>
            </ToggleGroup>
          </div>
        ) : (
          <span className="text-xs text-muted-foreground">
            {t(`capabilities:${i18nPrefix}.options.${action}`)}
          </span>
        )}
      </CardContent>
    </Card>
  );
}
