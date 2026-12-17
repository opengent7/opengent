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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Skeleton } from "~/components/ui/skeleton";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { pendingImageId, projectImagesQuery } from "~/features/custom-images/api";
import { instanceRuntimesQuery } from "~/features/instances/api";

const KEEP_IMAGE = "__keep__";
const STANDARD_IMAGE = "__standard__";

type UpgradeChoice = {
  runtimeVersionId?: string;
  customImageId?: string | null;
};

type UpgradeInstanceDialogProps = {
  tenant: string;
  tenantId: string;
  instance: components["schemas"]["Instance"];
  onClose: () => void;
  onConfirm: (choice: UpgradeChoice) => Promise<void>;
};

export function UpgradeInstanceDialog({
  tenant,
  tenantId,
  instance,
  onClose,
  onConfirm,
}: UpgradeInstanceDialogProps) {
  const { t } = useTranslation(["instances", "common"]);
  const query = useQuery(instanceRuntimesQuery(tenantId));
  const imagesQuery = useQuery({
    ...projectImagesQuery(tenant, instance.project_id),
    retry: false,
  });
  const [selected, setSelected] = useState<string>();
  const [imageChoice, setImageChoice] = useState<string>(KEEP_IMAGE);
  const [confirming, setConfirming] = useState(false);

  const versions = query.data?.items.filter((rt) => rt.status === "published") ?? [];
  const defaultChosen =
    versions.find(
      (rt) =>
        rt.is_default &&
        rt.id !== instance.runtime_version_id &&
        rt.id !== instance.pending_runtime_version_id,
    )?.id ??
    versions.find(
      (rt) =>
        rt.id !== instance.runtime_version_id && rt.id !== instance.pending_runtime_version_id,
    )?.id ??
    versions.find((rt) => rt.id === instance.runtime_version_id)?.id ??
    versions[0]?.id;
  const keepRuntimeId = instance.pending_runtime_version_id || instance.runtime_version_id;
  const keepRuntimePublished = versions.some((rt) => rt.id === keepRuntimeId);
  // 只换镜像且未显式选择版本时保持当前（或待生效）Runtime，避免附带升级到平台默认版本。
  const chosen =
    selected ??
    (imageChoice !== KEEP_IMAGE && keepRuntimePublished ? keepRuntimeId : defaultChosen);
  const version = versions.find((rt) => rt.id === chosen);

  const pendingImg = pendingImageId(instance);
  const effectiveImageId =
    pendingImg !== undefined ? pendingImg : (instance.custom_image_id ?? null);
  const availableImages = imagesQuery.data?.items ?? [];
  const canChooseImage = imagesQuery.data?.can_choose ?? false;
  const canChooseStandard = imagesQuery.data?.can_choose_standard ?? true;
  const selectableImages = canChooseImage
    ? availableImages.filter((img) => img.id !== effectiveImageId)
    : [];
  const allowStandardSwitch = canChooseImage && canChooseStandard && effectiveImageId !== null;
  const showImageField = allowStandardSwitch || selectableImages.length > 0;
  const imageOptions = [
    { value: KEEP_IMAGE, label: t("instances:upgrade.keepImage") },
    ...(allowStandardSwitch
      ? [{ value: STANDARD_IMAGE, label: t("instances:upgrade.standardImage") }]
      : []),
    ...selectableImages.map((img) => ({
      value: img.id,
      label: `${img.name} (${img.key})`,
    })),
  ];

  const runtimeChanged = Boolean(
    version &&
    version.id !== instance.runtime_version_id &&
    version.id !== instance.pending_runtime_version_id,
  );
  const customImageId: string | null | undefined =
    imageChoice === KEEP_IMAGE ? undefined : imageChoice === STANDARD_IMAGE ? null : imageChoice;
  const imageChanged = customImageId !== undefined && customImageId !== effectiveImageId;
  const valid = runtimeChanged || imageChanged;

  const targetImageLabel =
    imageChoice === STANDARD_IMAGE
      ? t("instances:upgrade.standardImage")
      : (availableImages.find((img) => img.id === imageChoice)?.name ?? imageChoice);

  const confirmDescription = () => {
    const running = instance.state === "running";
    if (runtimeChanged && imageChanged && version) {
      return t(
        running ? "instances:upgrade.confirmBothRunning" : "instances:upgrade.confirmBothNextStart",
        { name: instance.name, version: version.version, image: targetImageLabel },
      );
    }
    if (imageChanged) {
      return t(
        running
          ? "instances:upgrade.confirmImageRunning"
          : "instances:upgrade.confirmImageNextStart",
        { name: instance.name, image: targetImageLabel },
      );
    }
    return t(running ? "instances:upgrade.confirmRunning" : "instances:upgrade.confirmNextStart", {
      name: instance.name,
      version: version?.version ?? "",
    });
  };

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
            <FieldGroup>
              <Field>
                <FieldLabel>{t("instances:upgrade.version")}</FieldLabel>
                <OptionSelect
                  label={t("instances:upgrade.version")}
                  value={chosen}
                  onChange={setSelected}
                  options={versions.map((rt) => {
                    const base = rt.is_default
                      ? t("instances:upgrade.defaultVersion", { version: rt.version })
                      : rt.version;
                    return {
                      value: rt.id,
                      label:
                        rt.id === instance.runtime_version_id
                          ? t("instances:upgrade.currentVersion", { version: base })
                          : base,
                    };
                  })}
                />
              </Field>
              {showImageField ? (
                <Field>
                  <FieldLabel>{t("instances:upgrade.customImage")}</FieldLabel>
                  <OptionSelect
                    label={t("instances:upgrade.customImage")}
                    value={imageChoice}
                    onChange={setImageChoice}
                    options={imageOptions}
                  />
                  <FieldDescription>{t("instances:upgrade.customImageHelp")}</FieldDescription>
                </Field>
              ) : null}
              {!valid ? (
                <FieldDescription>{t("instances:upgrade.noChanges")}</FieldDescription>
              ) : null}
            </FieldGroup>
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
      {confirming && valid ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) setConfirming(false);
          }}
          title={t("instances:actions.upgrade.label")}
          description={confirmDescription()}
          confirmLabel={t("common:actions.confirm")}
          onConfirm={async () => {
            await onConfirm({
              // 后端省略 runtime_version_id 时会升级到平台默认版本，因此始终显式传入所选（或保持的）版本。
              runtimeVersionId: version?.id ?? keepRuntimeId,
              ...(imageChanged ? { customImageId } : {}),
            });
            onClose();
          }}
        />
      ) : null}
    </>
  );
}
