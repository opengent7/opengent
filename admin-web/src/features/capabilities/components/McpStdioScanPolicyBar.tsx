import { ScanPolicyBar } from "~/features/capabilities/components/ScanPolicyBar";

export function McpStdioScanPolicyBar({ tenant }: { tenant: string }) {
  return (
    <ScanPolicyBar tenant={tenant} field="mcp_stdio_scan_high_action" i18nPrefix="scan.mcpPolicy" />
  );
}
