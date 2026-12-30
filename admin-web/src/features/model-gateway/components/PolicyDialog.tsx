import type { components } from "@opengent/sdk";

import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import type { GatewayPolicy, GatewayProvider, RouteGroup } from "~/features/model-gateway/api";

const loadPolicyDialogBody = () =>
  import("~/features/model-gateway/components/PolicyDialogBody").then((m) => ({
    default: m.PolicyDialogBody,
  }));

type Project = components["schemas"]["Project"];

export type PolicyDialogProps = {
  open?: boolean;
  tenant: string;
  policy: GatewayPolicy | null;
  projects: readonly Project[];
  providers: readonly GatewayProvider[];
  routeGroups: readonly RouteGroup[];
  refsReady?: { projects: boolean; providers: boolean; routeGroups: boolean };
  refsError?: boolean;
  onClose: () => void;
};

export function PolicyDialog({ open = true, ...props }: PolicyDialogProps) {
  if (!open) return null;
  return (
    <LazyDialogBoundary
      load={loadPolicyDialogBody}
      componentProps={props}
      onClose={props.onClose}
    />
  );
}
