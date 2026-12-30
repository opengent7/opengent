import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { PlatformModelGatewayPluginsSection } from "~/features/platform/components/ModelGatewayPluginsPage";
import { ModelGatewaySettingsCard } from "~/features/platform/components/ModelGatewaySettingsCard";

type SystemSettingsGatewayTabProps = {
  hash?: string;
  scrollKey?: string;
  gatewaySettled: boolean;
  onMounted?: () => void;
};

export function SystemSettingsGatewayTab({
  hash,
  scrollKey,
  gatewaySettled,
  onMounted,
}: SystemSettingsGatewayTabProps) {
  const { t } = useTranslation("nav");
  const activeHash = (hash ?? (typeof window !== "undefined" ? window.location.hash : "")).replace(
    /^#/,
    "",
  );
  const scrolledTokenRef = useRef<string | null>(null);

  useEffect(() => {
    onMounted?.();
  }, [onMounted]);

  useEffect(() => {
    if (activeHash !== "model-gateway-plugins") {
      scrolledTokenRef.current = null;
      return;
    }
    if (!gatewaySettled) return;
    const target = document.getElementById("model-gateway-plugins");
    if (!target) return;
    const token = scrollKey ?? `gateway#${activeHash}`;
    if (scrolledTokenRef.current === token) return;
    scrolledTokenRef.current = token;
    target.scrollIntoView?.({ behavior: "smooth", block: "start" });
  }, [activeHash, scrollKey, gatewaySettled]);

  return (
    <>
      <ModelGatewaySettingsCard />
      <section id="model-gateway-plugins" className="flex scroll-mt-6 flex-col gap-3">
        <div className="flex flex-col gap-0.5">
          <h2 className="text-sm font-medium">{t("items.platformModelGatewayPlugins")}</h2>
          <p className="text-xs text-muted-foreground">
            {t("descriptions.platformModelGatewayPlugins")}
          </p>
        </div>
        <PlatformModelGatewayPluginsSection />
      </section>
    </>
  );
}
