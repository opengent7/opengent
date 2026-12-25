import type { components } from "@opengent/sdk";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { ArchiveDropzone } from "~/components/ArchiveDropzone";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { FormDialogFooter } from "~/components/FormDialogFooter";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "~/components/ui/dialog";
import { Field, FieldGroup, FieldLabel } from "~/components/ui/field";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { catalogKeys, uploadAgentArtifact } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Platform = components["schemas"]["AgentArtifact"]["platform"];
type UploadArtifactDialogProps = {
  agentKey: string;
  agentName: string;
  version: string;
  onClose: () => void;
};

const PLATFORMS: Platform[] = ["linux-x64", "linux-arm64"];
const MAX_ARTIFACT_BYTES = 1 << 30;

export function UploadArtifactDialog({
  agentKey,
  agentName,
  version,
  onClose,
}: UploadArtifactDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const [platform, setPlatform] = useState<Platform>("linux-x64");
  const [file, setFile] = useState<File | null>(null);
  const tooBig = file !== null && file.size > MAX_ARTIFACT_BYTES;
  const upload = useApiMutation({
    mutationFn: () => uploadAgentArtifact(agentKey, version, platform, file!),
    invalidate: [catalogKeys.versions(agentKey)],
    success: t("platform:agents.artifacts.uploaded", { version, platform }),
    onSuccess: onClose,
    toastError: false,
  });
  const guard = useDirtyGuard({
    dirty: file !== null || platform !== "linux-x64",
    blocked: upload.isPending,
    onClose,
  });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t("platform:agents.artifacts.uploadTitle", { name: agentName, version })}
          </DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {upload.error ? <ErrorAlert error={upload.error} /> : null}
          <Field>
            <FieldLabel>{t("platform:agents.artifacts.platform")}</FieldLabel>
            <OptionSelect
              label={t("platform:agents.artifacts.platform")}
              value={platform}
              options={PLATFORMS.map((p) => ({ value: p, label: p }))}
              onChange={(v) => setPlatform(v === "linux-arm64" ? "linux-arm64" : "linux-x64")}
            />
          </Field>
          <ArchiveDropzone
            file={file}
            onFileSelect={setFile}
            accept=".tar.gz,.tgz,application/gzip"
            label={t("platform:agents.artifacts.chooseFile")}
            help={t("platform:agents.artifacts.fileHelp")}
            error={tooBig ? t("platform:agents.artifacts.tooBig") : undefined}
            invalid={tooBig}
          />
        </FieldGroup>
        <FormDialogFooter
          cancelLabel={t("common:actions.cancel")}
          submitLabel={t("platform:agents.artifacts.uploadAction")}
          onCancel={guard.requestClose}
          onSubmit={() => upload.mutate()}
          disabled={file === null || tooBig}
          saving={upload.isPending}
        />
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
