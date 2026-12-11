import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { instanceRuntimesQuery } from "~/features/instances/api";

type UpgradeInstanceDialogProps = {
  tenantId: string;
  instance: components["schemas"]["Instance"];
  onClose: () => void;
  onConfirm: (version: string) => Promise<void>;
};

export function UpgradeInstanceDialog({
  tenantId,
  instance,
  onClose,
  onConfirm,
}: UpgradeInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
  const query = useQuery(instanceRuntimesQuery(tenantId));
  const [selected, setSelected] = useState<string>();
  const [confirming, setConfirming] = useState(false);
  const versions = query.data?.items.filter((rt) => rt.status === "published") ?? [];
  const chosen = selected ?? versions.find((rt) => rt.is_default)?.id ?? versions[0]?.id;
  const version = versions.find((rt) => rt.id === chosen);
  const valid = Boolean(
    version &&
    version.id !== instance.runtime_version_id &&
    version.id !== instance.pending_runtime_version_id,
  );
  return (
    <>
      <Dialog open={!confirming} onOpenChange={(open) => !open && onClose()}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>{t("instances:actions.upgrade.label")}</DialogTitle>
          </DialogHeader>
          {query.isPending ? (
            <Skeleton className="h-16" />
          ) : query.isError ? (
            <ErrorAlert error={query.error} onRetry={() => void query.refetch()} />
          ) : versions.length === 0 ? (
            <p>{t("instances:upgrade.empty")}</p>
          ) : (
            <Field>
              <FieldLabel>{t("instances:upgrade.version")}</FieldLabel>
              <OptionSelect
                label={t("instances:upgrade.version")}
                value={chosen}
                onChange={setSelected}
                options={versions.map((rt) => ({
                  value: rt.id,
                  label: rt.is_default
                    ? t("instances:upgrade.defaultVersion", { version: rt.version })
                    : rt.version,
                }))}
              />
              {!valid ? (
                <FieldDescription>{t("instances:upgrade.sameVersion")}</FieldDescription>
              ) : null}
            </Field>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button disabled={!valid} onClick={() => setConfirming(true)}>
              {t("common:actions.continue")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      {confirming && version ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) setConfirming(false);
          }}
          title={t("instances:actions.upgrade.label")}
          description={t(
            instance.state === "running"
              ? "instances:upgrade.confirmRunning"
              : "instances:upgrade.confirmNextStart",
            { name: instance.name, version: version.version },
          )}
          confirmLabel={t("common:actions.confirm")}
          onConfirm={async () => {
            await onConfirm(version.id);
            onClose();
          }}
        />
      ) : null}
    </>
  );
}
