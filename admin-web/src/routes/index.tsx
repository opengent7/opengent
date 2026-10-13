import { createFileRoute } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";

import { AppearanceSettings } from "~/components/appearance/AppearanceSettings";

export const Route = createFileRoute("/")({
  component: Home,
});

// W1 占位首页：W2 换成登录后的壳层与租户首页。
function Home() {
  const { t } = useTranslation();
  return (
    <main className="mx-auto flex min-h-svh w-full max-w-2xl flex-col justify-center gap-6 p-6">
      <header className="flex flex-col gap-1">
        <p className="text-sm text-muted-foreground">{t("app.console")}</p>
        <h1 className="text-2xl font-semibold tracking-tight">{t("home.title")}</h1>
        <p className="text-muted-foreground">{t("home.description")}</p>
      </header>
      <AppearanceSettings />
    </main>
  );
}
