import { PlugIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import type { ExternalPluginKey } from "~/features/model-gateway/components/ExternalConnectorEditor";

type PluginsDrawerButtonProps = {
  tenant: string;
  onAddConnector?: (pluginKey: ExternalPluginKey) => void;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
};

const loadPluginList = () =>
  import("~/features/model-gateway/components/PluginsPage").then((m) => ({
    default: m.PluginList,
  }));

export function PluginsDrawerButton({
  tenant,
  onAddConnector,
  open: controlledOpen,
  onOpenChange,
}: PluginsDrawerButtonProps) {
  const { t } = useTranslation(["modelGateway", "nav"]);
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = (next: boolean) => {
    setUncontrolledOpen(next);
    onOpenChange?.(next);
  };

  return (
    <>
      <Button type="button" variant="outline" size="sm" onClick={() => setOpen(true)}>
        <PlugIcon data-icon="inline-start" />
        {t("nav:items.modelGatewayPlugins")}
      </Button>
      {open ? (
        <Sheet open onOpenChange={setOpen}>
          <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-2xl">
            <SheetHeader className="border-b">
              <SheetTitle>{t("nav:items.modelGatewayPlugins")}</SheetTitle>
              <SheetDescription>{t("nav:descriptions.modelGatewayPlugins")}</SheetDescription>
            </SheetHeader>
            <div className="flex-1 overflow-y-auto p-6">
              <LazyPanelBoundary
                load={loadPluginList}
                componentProps={{
                  tenant,
                  compact: true,
                  onAddConnector: (pluginKey) => {
                    setOpen(false);
                    onAddConnector?.(pluginKey);
                  },
                }}
              />
            </div>
          </SheetContent>
        </Sheet>
      ) : null}
    </>
  );
}
