import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";

import { AdvancedSection } from "~/components/AdvancedSection";
import { Skeleton } from "~/components/ui/skeleton";
import { MultiCloudRolloutCard } from "~/features/platform/components/MultiCloudRolloutCard";
import { RelaySettingsSection } from "~/features/platform/components/RelaySettingsSection";
import { SandboxDriverSettingsCard } from "~/features/platform/components/SandboxDriverSettingsCard";
import { SandboxInstanceSettingsCard } from "~/features/platform/components/SandboxInstanceSettingsCard";
import {
  SecretEnvSettingsCard,
  secretEnvSettingsQuery,
} from "~/features/platform/components/SecretEnvSettingsCard";

export function SystemSettingsSandboxTab() {
  return (
    <>
      <RelaySettingsSection />
      <MultiCloudRolloutCard />
      <SandboxDriverSettingsCard />
      <SandboxInstanceSettingsCard />
      <SandboxAdvancedSection />
    </>
  );
}

function SandboxAdvancedSection() {
  const { t } = useTranslation("platform");
  const secretEnv = useQuery(secretEnvSettingsQuery());
  if (secretEnv.isPending) return <Skeleton className="h-12" />;
  const allowedCount = secretEnv.data?.bindable_t3code_env_names.length ?? 0;
  return (
    <AdvancedSection
      title={t("system.sandboxAdvancedTitle")}
      description={t("system.sandboxAdvancedDescription")}
      badge={
        allowedCount > 0
          ? t("system.sandboxAdvancedAllowedBadge", { count: allowedCount })
          : undefined
      }
      defaultOpen={allowedCount > 0}
      testId="platform-sandbox-advanced"
    >
      <SecretEnvSettingsCard />
    </AdvancedSection>
  );
}
