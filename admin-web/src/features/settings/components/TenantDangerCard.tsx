import type { components } from "@opengent/sdk";
import { useRouter } from "@tanstack/react-router";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { LazyDeferredDialog } from "~/components/LazyPanelBoundary";
import { Button } from "~/components/ui/button";
import { Card, CardDescription, CardFooter, CardHeader, CardTitle } from "~/components/ui/card";
import { useCancelTenantDeletion } from "~/features/settings/api";
import { deletionRemainingDays } from "~/features/settings/schema";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type TenantDangerCardProps = { tenant: components["schemas"]["Tenant"] };

const loadDeleteTenantDialog = () =>
  import("~/features/settings/components/DeleteTenantDialog").then((m) => ({
    default: m.DeleteTenantDialog,
  }));

export function TenantDangerCard({ tenant }: TenantDangerCardProps) {
  const { t } = useTranslation("settings");
  const { formatDateTime } = useTimeZoneFormats();
  const router = useRouter();
  const [open, setOpen] = useState(false);
  const [cancelOpen, setCancelOpen] = useState(false);
  const cancel = useCancelTenantDeletion(tenant, t("danger.cancelSuccess"));
  if (tenant.status === "deleting" && tenant.delete_after) {
    const remainingDays = deletionRemainingDays(tenant.delete_after);
    return (
      <Card>
        <CardHeader>
          <CardTitle>{t("danger.pendingTitle")}</CardTitle>
          <CardDescription>
            {t("danger.pendingDescription", {
              days: remainingDays,
              when: formatDateTime(tenant.delete_after),
            })}
          </CardDescription>
        </CardHeader>
        <CardFooter className="justify-end">
          <Button
            onClick={() => {
              cancel.reset();
              setCancelOpen(true);
            }}
          >
            {t("danger.cancel")}
          </Button>
        </CardFooter>
        {cancelOpen ? (
          <ConfirmDialog
            open
            onOpenChange={setCancelOpen}
            title={t("danger.cancelTitle")}
            description={t("danger.cancelDescription")}
            error={cancel.error ? <ErrorAlert error={cancel.error} /> : undefined}
            confirmLabel={t("danger.cancel")}
            onConfirm={async () => {
              await cancel.mutateAsync();
              await router.invalidate();
            }}
          />
        ) : null}
      </Card>
    );
  }
  return (
    <Card className="ring-destructive/40">
      <CardHeader>
        <CardTitle>{t("danger.title")}</CardTitle>
        <CardDescription>{t("danger.description")}</CardDescription>
      </CardHeader>
      <CardFooter className="justify-end border-destructive/30 bg-destructive/5">
        <Button variant="destructive" onClick={() => setOpen(true)}>
          {t("danger.delete")}
        </Button>
      </CardFooter>
      {open ? (
        <LazyDeferredDialog
          load={loadDeleteTenantDialog}
          onClose={() => setOpen(false)}
          componentProps={{ tenant, onClose: () => setOpen(false) }}
        />
      ) : null}
    </Card>
  );
}
