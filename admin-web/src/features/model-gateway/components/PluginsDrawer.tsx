import { PlugIcon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import type { ExternalPluginKey } from "~/features/model-gateway/components/ExternalConnectorEditor";
import { PluginList } from "~/features/model-gateway/components/PluginsPage";

type PluginsDrawerButtonProps = {
  tenant: string;
  onAddConnector?: (pluginKey: ExternalPluginKey) => void;
};

export function PluginsDrawerButton({ tenant, onAddConnector }: PluginsDrawerButtonProps) {
  const { t } = useTranslation(["modelGateway", "nav"]);
  const [open, setOpen] = useState(false);

  return (
    <>
      <Button type="button" variant="outline" size="sm" onClick={() => setOpen(true)}>
        <PlugIcon data-icon="inline-start" />
        {t("nav:items.modelGatewayPlugins")}
      </Button>
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-2xl">
          <SheetHeader className="border-b">
            <SheetTitle>{t("nav:items.modelGatewayPlugins")}</SheetTitle>
            <SheetDescription>{t("nav:descriptions.modelGatewayPlugins")}</SheetDescription>
          </SheetHeader>
          <div className="flex-1 overflow-y-auto p-6">
            <PluginList
              tenant={tenant}
              compact
              onAddConnector={(pluginKey) => {
                setOpen(false);
                onAddConnector?.(pluginKey);
              }}
            />
          </div>
        </SheetContent>
      </Sheet>
    </>
  );
}
