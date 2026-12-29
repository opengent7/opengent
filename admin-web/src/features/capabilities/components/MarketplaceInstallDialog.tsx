import type { components } from "@opengent/sdk";

import type { api } from "~/api/client";
import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";

export type MarketplaceItem = components["schemas"]["CapabilityMarketplaceItem"];
export type MarketplaceParam = components["schemas"]["CapabilityMarketplaceParam"];
export type CustomMcpPrefill = components["schemas"]["CapabilityMarketplaceCustomMcp"];
export type InstallMarketplaceResult = Awaited<
  ReturnType<typeof api.capabilities.installMarketplaceItem>
>;

export type MarketplaceInstallDialogProps = {
  tenant: string;
  projectId?: string;
  item: MarketplaceItem;
  onClose: () => void;
  onInstalled?: (res: InstallMarketplaceResult) => void;
};

const loadMarketplaceInstallDialogBody = () =>
  import("~/features/capabilities/components/MarketplaceInstallDialogBody").then((m) => ({
    default: m.MarketplaceInstallDialogBody,
  }));

export function MarketplaceInstallDialog(props: MarketplaceInstallDialogProps) {
  return (
    <LazyDialogBoundary
      load={loadMarketplaceInstallDialogBody}
      componentProps={props}
      onClose={props.onClose}
    />
  );
}
