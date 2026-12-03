import type { components } from "@opengent/sdk";
import { FileArchiveIcon } from "lucide-react";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { catalogKeys, uploadAgentArtifact } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatBytes } from "~/lib/format";
import { cn } from "~/lib/utils";

type Platform = components["schemas"]["AgentArtifact"]["platform"];
type UploadArtifactDialogProps = {
  agentKey: string;
  agentName: string;
  version: string;
  onClose: () => void;
};

const PLATFORMS: Platform[] = ["linux-x64", "linux-arm64"];
/** 与服务端上限一致（agentartifact.MaxArchiveBytes）。 */
const MAX_ARTIFACT_BYTES = 1 << 30;

/** 手动上传制品（离线环境，或没有 npm 来源的 Agent，例如 Cursor）。 */
export function UploadArtifactDialog({
  agentKey,
  agentName,
  version,
  onClose,
}: UploadArtifactDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const input = useRef<HTMLInputElement>(null);
  const [platform, setPlatform] = useState<Platform>("linux-x64");
  const [file, setFile] = useState<File | null>(null);
  const [dragging, setDragging] = useState(false);
  const tooBig = file !== null && file.size > MAX_ARTIFACT_BYTES;
  const upload = useApiMutation({
    mutationFn: () => uploadAgentArtifact(agentKey, version, platform, file!),
    invalidate: [catalogKeys.versions(agentKey)],
    success: t("platform:agents.artifacts.uploaded", { version, platform }),
    onSuccess: onClose,
  });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t("platform:agents.artifacts.uploadTitle", { name: agentName, version })}
          </DialogTitle>
          <DialogDescription>{t("platform:agents.artifacts.uploadDescription")}</DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel>{t("platform:agents.artifacts.platform")}</FieldLabel>
            <OptionSelect
              label={t("platform:agents.artifacts.platform")}
              value={platform}
              options={PLATFORMS.map((p) => ({ value: p, label: p }))}
              onChange={(v) => setPlatform(v === "linux-arm64" ? "linux-arm64" : "linux-x64")}
            />
          </Field>
          <Field data-invalid={tooBig}>
            <input
              ref={input}
              type="file"
              accept=".tar.gz,.tgz,application/gzip"
              className="sr-only"
              aria-label={t("platform:agents.artifacts.chooseFile")}
              onChange={(e) => setFile(e.target.files?.[0] ?? null)}
            />
            <button
              type="button"
              className={cn(
                "flex w-full cursor-pointer flex-col items-center justify-center gap-2 rounded-lg border border-dashed p-6 text-center transition-colors outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50",
                dragging
                  ? "border-primary bg-primary/10"
                  : "border-border hover:border-primary/60 hover:bg-muted/40",
              )}
              onClick={() => input.current?.click()}
              onDragOver={(e) => {
                e.preventDefault();
                setDragging(true);
              }}
              onDragLeave={() => setDragging(false)}
              onDrop={(e) => {
                e.preventDefault();
                setDragging(false);
                setFile(e.dataTransfer.files[0] ?? null);
              }}
            >
              <FileArchiveIcon className="size-6 text-muted-foreground" />
              <span className="text-sm font-medium">
                {file ? file.name : t("platform:agents.artifacts.chooseFile")}
              </span>
              {file ? (
                <span className="text-xs text-muted-foreground">{formatBytes(file.size)}</span>
              ) : null}
            </button>
            <FieldDescription>{t("platform:agents.artifacts.fileHelp")}</FieldDescription>
            {tooBig ? <FieldError>{t("platform:agents.artifacts.tooBig")}</FieldError> : null}
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={file === null || tooBig || upload.isPending}
            onClick={() => upload.mutate()}
          >
            {upload.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("platform:agents.artifacts.uploadAction")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
