import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import type { CustomMcpPrefill } from "~/features/capabilities/components/CapabilityDiscoverSection";
import type { Mcp } from "~/features/capabilities/components/mcpDialogTypes";

const loadMcpDialogBody = () =>
  import("~/features/capabilities/components/McpDialogBody").then((m) => ({
    default: m.McpDialogBody,
  }));

export type McpDialogProps = {
  open?: boolean;
  tenant: string;
  projectId?: string;
  initial: Mcp | null;
  prefill?: CustomMcpPrefill | null;
  onClose: () => void;
  onCreated?: (m: Mcp) => void;
};

export function McpDialog({ open = true, ...props }: McpDialogProps) {
  if (!open) return null;
  return (
    <LazyDialogBoundary load={loadMcpDialogBody} componentProps={props} onClose={props.onClose} />
  );
}
