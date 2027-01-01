import { ScanPolicyBar } from "~/features/capabilities/components/ScanPolicyBar";

export function SkillScanPolicyBar({ tenant }: { tenant: string }) {
  return <ScanPolicyBar tenant={tenant} field="skill_scan_high_action" i18nPrefix="scan.policy" />;
}
