import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { machineKeys, tenantHeaders } from "~/features/machines/api";
import { SandboxStaleRevisionAlert } from "~/features/machines/components/SandboxTargetSettingsEditor";
import {
  isStaleSandboxRevision,
  type SandboxRevision,
} from "~/features/machines/sandboxCapabilities";
import { useApiMutation } from "~/hooks/useApiMutation";

type Migration = components["schemas"]["SandboxPlatformEntryMigration"];

export const PLATFORM_ENTRY_MIGRATIONS = [
  "keep_until_rebuild",
  "rebuild_on_next_wake",
] as const satisfies readonly Migration[];

type PlatformEntryMigrationEditorProps = {
  tenant: string;
  revision?: SandboxRevision;
  targetId: string;
  current: Migration;
};

export function PlatformEntryMigrationEditor({
  tenant,
  targetId,
  revision,
  current,
}: PlatformEntryMigrationEditorProps) {
  const { t } = useTranslation(["machines", "common"]);
  const queryClient = useQueryClient();
  const [value, setValue] = useState<Migration>(current);
  const save = useApiMutation({
    mutationFn: () =>
      api.targets.update({
        path: { target: targetId },
        headers: tenantHeaders(tenant),
        body: { ...revision, platform_entry_migration: value },
      }),
    invalidate: [machineKeys.target(tenant, targetId), machineKeys.targetLists(tenant)],
    success: t("machines:sandbox.platformEntryMigrationSaved"),
    toastError: false,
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
          <Button
            size="sm"
            disabled={save.isPending || isStaleSandboxRevision(save.error)}
            onClick={() => save.mutate()}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.save")}
          </Button>
        ) : null}
      </div>
      <FieldDescription>
        {t(`machines:sandbox.platformEntryMigrationHelp.${value}`)}
      </FieldDescription>
      {isStaleSandboxRevision(save.error) ? (
        <SandboxStaleRevisionAlert
          error={save.error}
          onReload={() => {
            save.reset();
            void queryClient.invalidateQueries({ queryKey: machineKeys.target(tenant, targetId) });
          }}
        />
      ) : save.error ? (
        <ErrorAlert error={save.error} />
      ) : null}
    </Field>
  );
}
