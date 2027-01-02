import { SlidersHorizontalIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { LazyDeferredDialog, LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import type { GatewaySettingsFormProps } from "~/features/model-gateway/components/GatewaySettingsDrawerBody";
import type { Namespace } from "~/i18n";

export type GatewaySettingsSection = "runtime" | "protection" | "d129" | "keys" | "compat";

const GATEWAY_SETTINGS_NAMESPACES: readonly Namespace[] = [
  "modelGateway",
  "gatewaySwitches",
  "settings",
];

type GatewaySettingsDrawerProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  focusSection?: GatewaySettingsSection;
};

const loadGatewaySettingsDrawerBody = () =>
  import("~/features/model-gateway/components/GatewaySettingsDrawerBody").then((m) => ({
    default: m.GatewaySettingsDrawerBody,
  }));

const loadGatewaySettingsForm = () =>
  import("~/features/model-gateway/components/GatewaySettingsDrawerBody").then((m) => ({
    default: m.GatewaySettingsForm,
  }));

export function GatewaySettingsButton({
  tenant,
  focusSection,
  label,
  variant = "outline",
  size = "sm",
  open: controlledOpen,
  onOpenChange,
}: {
  tenant: string;
  focusSection?: GatewaySettingsSection;
  label?: string;
  variant?: "outline" | "ghost" | "secondary" | "default";
  size?: "sm" | "default";
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
}) {
  const { t } = useTranslation("common");
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = (next: boolean) => {
    setUncontrolledOpen(next);
    onOpenChange?.(next);
  };

  return (
    <>
      <Button type="button" variant={variant} size={size} onClick={() => setOpen(true)}>
        <SlidersHorizontalIcon data-icon="inline-start" />
        {label ?? t("gatewayNotice.trigger")}
      </Button>
      <GatewaySettingsDrawer
        tenant={tenant}
        open={open}
        onOpenChange={setOpen}
        focusSection={focusSection}
      />
    </>
  );
}

export function GatewaySettingsDrawer({
  tenant,
  open,
  onOpenChange,
  focusSection,
}: GatewaySettingsDrawerProps) {
  if (!open) return null;
  return (
    <LazyDeferredDialog
      load={loadGatewaySettingsDrawerBody}
      namespaces={GATEWAY_SETTINGS_NAMESPACES}
      componentProps={{ tenant, open, onOpenChange, focusSection }}
      onClose={() => onOpenChange(false)}
    />
  );
}

export function GatewaySettingsForm(props: GatewaySettingsFormProps) {
  return (
    <LazyPanelBoundary
      load={loadGatewaySettingsForm}
      namespaces={GATEWAY_SETTINGS_NAMESPACES}
      componentProps={props}
    />
  );
}
