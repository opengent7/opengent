import { MultiCloudRolloutCard } from "~/features/platform/components/MultiCloudRolloutCard";
import { RelaySettingsSection } from "~/features/platform/components/RelaySettingsSection";
import { SandboxDriverSettingsCard } from "~/features/platform/components/SandboxDriverSettingsCard";
import { SandboxInstanceSettingsCard } from "~/features/platform/components/SandboxInstanceSettingsCard";

export function SystemSettingsSandboxTab() {
  return (
    <>
      <SandboxDriverSettingsCard />
      <SandboxInstanceSettingsCard />
      <RelaySettingsSection />
      <MultiCloudRolloutCard />
    </>
  );
}
