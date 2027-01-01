import { SlidersHorizontalIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import type { GatewaySettingsFormProps } from "~/features/model-gateway/components/GatewaySettingsDrawerBody";

export type GatewaySettingsSection = "runtime" | "protection" | "d129" | "keys" | "compat";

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
  const { t } = useTranslation("modelGateway");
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
        {label ?? t("gatewaySettings.trigger")}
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
    <LazyDialogBoundary
      load={loadGatewaySettingsDrawerBody}
      componentProps={{ tenant, open, onOpenChange, focusSection }}
      onClose={() => onOpenChange(false)}
    />
  );
}

export function GatewaySettingsForm(props: GatewaySettingsFormProps) {
  return <LazyPanelBoundary load={loadGatewaySettingsForm} componentProps={props} />;
}
