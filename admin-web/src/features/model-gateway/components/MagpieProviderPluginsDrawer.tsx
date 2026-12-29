import { PlugIcon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import { LazyPanelBoundary } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import type { ProviderPlugin } from "~/features/model-gateway/api";

type MagpieProviderPluginsDrawerButtonProps = {
  tenant: string;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  onOpenSettings?: () => void;
};

const loadMagpieProviderPluginsPanel = () =>
  import("~/features/model-gateway/components/MagpieProviderPluginsDrawerBody").then((m) => ({
    default: m.MagpieProviderPluginsPanel,
  }));

const loadMagpiePluginSignInDialog = () =>
  import("~/features/model-gateway/components/MagpiePluginSignInDialog").then((m) => ({
    default: m.MagpiePluginSignInDialog,
  }));

export function MagpieProviderPluginsDrawerButton({
  tenant,
  open: controlledOpen,
  onOpenChange,
  onOpenSettings,
}: MagpieProviderPluginsDrawerButtonProps) {
  const { t } = useTranslation("modelGateway");
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false);
  const [signInPlugin, setSignInPlugin] = useState<ProviderPlugin | null>(null);
  const subViewCloseRef = useRef<(() => "handled" | "busy" | "none") | null>(null);
  const open = controlledOpen ?? uncontrolledOpen;
  const setOpen = (next: boolean) => {
    setUncontrolledOpen(next);
    onOpenChange?.(next);
  };

  return (
    <>
      <Button type="button" variant="outline" size="sm" onClick={() => setOpen(true)}>
        <PlugIcon data-icon="inline-start" />
        {t("magpiePlugins.button")}
      </Button>
      {open && signInPlugin === null ? (
        <Sheet
          open
          onOpenChange={(next) => {
            if (!next) {
              const handled = subViewCloseRef.current?.();
              if (handled === "handled" || handled === "busy") return;
            }
            setOpen(next);
          }}
        >
          <SheetContent side="right" className="flex w-full flex-col p-0 sm:max-w-2xl">
            <SheetHeader className="border-b">
              <SheetTitle>{t("magpiePlugins.title")}</SheetTitle>
              <SheetDescription>{t("magpiePlugins.description")}</SheetDescription>
            </SheetHeader>
            <div className="flex-1 overflow-y-auto p-6">
              <LazyPanelBoundary
                load={loadMagpieProviderPluginsPanel}
                componentProps={{
                  tenant,
                  subViewCloseRef,
                  onOpenSignIn: (plugin) => setSignInPlugin(plugin),
                  onOpenSettings: () => {
                    setOpen(false);
                    onOpenSettings?.();
                  },
                }}
              />
            </div>
          </SheetContent>
        </Sheet>
      ) : null}
      {signInPlugin !== null ? (
        <LazyDialogBoundary
          load={loadMagpiePluginSignInDialog}
          componentProps={{
            tenant,
            plugin: signInPlugin,
            onClose: () => setSignInPlugin(null),
          }}
          onClose={() => setSignInPlugin(null)}
        />
      ) : null}
    </>
  );
}
