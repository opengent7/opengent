import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import { useApiMutation } from "~/hooks/useApiMutation";

type Migration = components["schemas"]["SandboxPlatformEntryMigration"];

export const PLATFORM_ENTRY_MIGRATIONS = [
  "keep_until_rebuild",
  "rebuild_on_next_wake",
] as const satisfies readonly Migration[];

type PlatformEntryMigrationEditorProps = {
  tenant: string;
  targetId: string;
  current: Migration;
};

/**
 * 修改平台入口后已有实例的处理（确认事项 54，租户管理员）：默认重建前沿用原入口；也可以在下一次启动或唤醒时自动重建到新入口
 * （先做重建前快照，数据从快照恢复）。
 */
export function PlatformEntryMigrationEditor({
  tenant,
  targetId,
  current,
}: PlatformEntryMigrationEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const [value, setValue] = useState<Migration>(current);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: { platform_entry_migration: value },
      }),
    invalidate: [machineKeys.targets(tenant)],
    success: t("machines:sandbox.platformEntryMigrationSaved"),
  });
  return (
    <Field>
      <FieldLabel>{t("machines:sandbox.platformEntryMigration")}</FieldLabel>
      <div className="flex items-center gap-2">
        <OptionSelect
          label={t("machines:sandbox.platformEntryMigration")}
          value={value}
          disabled={save.isPending}
          className="w-72"
          options={PLATFORM_ENTRY_MIGRATIONS.map((v) => ({
            value: v,
            label: t(`machines:sandbox.platformEntryMigrations.${v}`),
          }))}
          onChange={(v) => setValue(v as Migration)}
        />
        {value !== current ? (
          <Button size="sm" disabled={save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        ) : null}
      </div>
      <FieldDescription>
        {t(`machines:sandbox.platformEntryMigrationHelp.${value}`)}
      </FieldDescription>
    </Field>
  );
}
