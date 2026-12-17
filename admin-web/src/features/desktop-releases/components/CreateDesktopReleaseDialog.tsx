import type { components } from "@opengent/sdk";
import { PlusIcon, Trash2Icon } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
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
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { desktopReleaseKeys } from "~/features/desktop-releases/api";
import { DESKTOP_SEMVER_RE } from "~/features/desktop-releases/schema";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type CreateReq = components["schemas"]["CreateDesktopReleaseRequest"];
type Channel = CreateReq["channel"];
type Platform = CreateReq["platform"];

type FileDraft = { id: number; name: string; sizeText: string; sha512: string };

const IDENT_RE = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
const SHA256_RE = /^[A-Fa-f0-9]{64}$/;
// 64 字节 SHA-512 经标准 Base64 编码后恒为 88 个字符（86 字符 + "=="）。
const SHA512_BASE64_RE = /^[A-Za-z0-9+/]{86}==$/;
const CHANNELS: readonly Channel[] = ["stable", "beta"];
const PLATFORMS: readonly Platform[] = ["mac", "win", "linux"];
const ARCHES_BY_PLATFORM: Record<Platform, readonly string[]> = {
  mac: ["arm64", "x64", "universal"],
  win: ["x64", "arm64", "ia32"],
  linux: ["x64", "arm64", "armv7l"],
};

export function CreateDesktopReleaseDialog({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation(["platform", "common"]);
  const [version, setVersion] = useState("");
  const [channel, setChannel] = useState<Channel>("stable");
  const [platform, setPlatform] = useState<Platform>("mac");
  const [arch, setArch] = useState("arm64");
  const [sha256, setSha256] = useState("");
  const [stagingText, setStagingText] = useState("100");
  const [nextFileId, setNextFileId] = useState(2);
  const [files, setFiles] = useState<FileDraft[]>([{ id: 1, name: "", sizeText: "", sha512: "" }]);
  const [submitted, setSubmitted] = useState(false);

  const versionValid = DESKTOP_SEMVER_RE.test(version.trim());
  const archValid = IDENT_RE.test(arch.trim());
  const sha256Valid = SHA256_RE.test(sha256.trim());
  const stagingTrim = stagingText.trim();
  const stagingNum = stagingTrim === "" ? 100 : Number(stagingTrim);
  const stagingValid =
    stagingTrim === "" ||
    (/^\d+$/.test(stagingTrim) &&
      Number.isInteger(stagingNum) &&
      stagingNum >= 0 &&
      stagingNum <= 100);

  const fileNameCounts = new Map<string, number>();
  for (const f of files) {
    const trimmed = f.name.trim();
    if (trimmed) fileNameCounts.set(trimmed, (fileNameCounts.get(trimmed) ?? 0) + 1);
  }
  const fileValidity = files.map((f) => {
    const trimmedName = f.name.trim();
    const sizeNum = Number(f.sizeText.trim());
    const duplicate = trimmedName !== "" && (fileNameCounts.get(trimmedName) ?? 0) > 1;
    return {
      name: IDENT_RE.test(trimmedName) && !duplicate,
      duplicate,
      size: /^\d+$/.test(f.sizeText.trim()) && Number.isSafeInteger(sizeNum) && sizeNum >= 1,
      sha512: SHA512_BASE64_RE.test(f.sha512.trim()),
    };
  });
  const filesValid = files.length > 0 && fileValidity.every((v) => v.name && v.size && v.sha512);
  const allValid = versionValid && archValid && sha256Valid && stagingValid && filesValid;

  const create = useApiMutation({
    mutationFn: () =>
      api.desktopReleases.create({
        body: {
          version: version.trim(),
          channel,
          platform,
          arch: arch.trim(),
          sha256: sha256.trim().toLowerCase(),
          ...(stagingTrim === "" ? {} : { staging_percentage: stagingNum }),
          files: files.map((f) => ({
            name: f.name.trim(),
            size: Number(f.sizeText.trim()),
            sha512: f.sha512.trim(),
          })),
        },
      }),
    invalidate: [desktopReleaseKeys.releases()],
    success: () => t("platform:desktop.registered", { version: version.trim() }),
    onSuccess: onClose,
    toastError: false,
  });

  const dirty =
    version !== "" ||
    channel !== "stable" ||
    platform !== "mac" ||
    arch !== "arm64" ||
    sha256 !== "" ||
    stagingText !== "100" ||
    files.length > 1 ||
    files.some((f) => f.name !== "" || f.sizeText !== "" || f.sha512 !== "");
  const guard = useDirtyGuard({ dirty, blocked: create.isPending, onClose });

  const updateFile = (id: number, patch: Partial<Omit<FileDraft, "id">>) =>
    setFiles((prev) => prev.map((f) => (f.id === id ? { ...f, ...patch } : f)));

  const onSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    setSubmitted(true);
    if (!allValid) return;
    create.mutate();
  };

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("platform:desktop.registerTitle")}</DialogTitle>
          <DialogDescription>{t("platform:desktop.registerDescription")}</DialogDescription>
        </DialogHeader>
        <form noValidate onSubmit={onSubmit}>
          <FieldGroup>
            {create.error ? <ErrorAlert error={create.error} /> : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <Field data-invalid={submitted && !versionValid}>
                <FieldLabel htmlFor="dr-version">{t("platform:desktop.version")}</FieldLabel>
                <Input
                  id="dr-version"
                  className="font-mono"
                  placeholder="1.2.0"
                  aria-invalid={submitted && !versionValid}
                  value={version}
                  onChange={(e) => setVersion(e.target.value)}
                />
                {submitted && !versionValid ? (
                  <FieldError>{t("platform:desktop.validation.version")}</FieldError>
                ) : null}
              </Field>
              <Field>
                <FieldLabel>{t("platform:desktop.channel")}</FieldLabel>
                <OptionSelect
                  label={t("platform:desktop.channel")}
                  value={channel}
                  options={CHANNELS.map((c) => ({
                    value: c,
                    label: t(`platform:desktop.channels.${c}`),
                  }))}
                  onChange={(v) => setChannel(v as Channel)}
                />
              </Field>
              <Field>
                <FieldLabel>{t("platform:desktop.platform")}</FieldLabel>
                <OptionSelect
                  label={t("platform:desktop.platform")}
                  value={platform}
                  options={PLATFORMS.map((p) => ({
                    value: p,
                    label: t(`platform:desktop.platforms.${p}`),
                  }))}
                  onChange={(v) => {
                    const next = v as Platform;
                    setPlatform(next);
                    // 仅当当前架构是上一个平台的预设值、且新平台不支持时才替换；手工填写的值保持不变。
                    if (
                      ARCHES_BY_PLATFORM[platform].includes(arch) &&
                      !ARCHES_BY_PLATFORM[next].includes(arch)
                    ) {
                      setArch(ARCHES_BY_PLATFORM[next][0]!);
                    }
                  }}
                />
              </Field>
              <Field data-invalid={submitted && !archValid}>
                <FieldLabel htmlFor="dr-arch">{t("platform:desktop.arch")}</FieldLabel>
                <Input
                  id="dr-arch"
                  className="font-mono"
                  list="dr-arch-suggestions"
                  placeholder={ARCHES_BY_PLATFORM[platform][0]}
                  aria-invalid={submitted && !archValid}
                  value={arch}
                  onChange={(e) => setArch(e.target.value)}
                />
                <datalist id="dr-arch-suggestions">
                  {ARCHES_BY_PLATFORM[platform].map((a) => (
                    <option key={a} value={a} />
                  ))}
                </datalist>
                {submitted && !archValid ? (
                  <FieldError>{t("platform:desktop.validation.arch")}</FieldError>
                ) : null}
              </Field>
            </div>
            <Field data-invalid={submitted && !sha256Valid}>
              <FieldLabel htmlFor="dr-sha256">{t("platform:desktop.sha256")}</FieldLabel>
              <Input
                id="dr-sha256"
                className="font-mono text-xs"
                placeholder={t("platform:desktop.sha256Placeholder")}
                aria-invalid={submitted && !sha256Valid}
                value={sha256}
                onChange={(e) => setSha256(e.target.value)}
              />
              <FieldDescription>{t("platform:desktop.sha256Help")}</FieldDescription>
              {submitted && !sha256Valid ? (
                <FieldError>{t("platform:desktop.validation.sha256")}</FieldError>
              ) : null}
            </Field>
            <Field data-invalid={submitted && !stagingValid}>
              <FieldLabel htmlFor="dr-staging">{t("platform:desktop.staging")}</FieldLabel>
              <Input
                id="dr-staging"
                inputMode="numeric"
                className="w-32 tabular-nums"
                aria-invalid={submitted && !stagingValid}
                value={stagingText}
                onChange={(e) => setStagingText(e.target.value)}
              />
              <FieldDescription>{t("platform:desktop.stagingHelp")}</FieldDescription>
              {submitted && !stagingValid ? (
                <FieldError>{t("platform:desktop.validation.staging")}</FieldError>
              ) : null}
            </Field>
            <div className="flex flex-col gap-2">
              <div className="flex items-center justify-between gap-2">
                <span className="text-sm font-medium">{t("platform:desktop.files")}</span>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  onClick={() => {
                    setFiles((prev) => [
                      ...prev,
                      { id: nextFileId, name: "", sizeText: "", sha512: "" },
                    ]);
                    setNextFileId((n) => n + 1);
                  }}
                >
                  <PlusIcon data-icon="inline-start" />
                  {t("platform:desktop.addFile")}
                </Button>
              </div>
              {files.map((file, idx) => {
                const v = fileValidity[idx]!;
                return (
                  <div
                    key={file.id}
                    className="flex flex-col gap-2 rounded-lg border bg-muted/20 p-3"
                  >
                    <div className="flex items-start gap-2">
                      <div className="grid flex-1 gap-2 sm:grid-cols-2">
                        <Field data-invalid={submitted && !v.name}>
                          <FieldLabel htmlFor={`dr-file-name-${file.id}`}>
                            {t("platform:desktop.fileName")}
                          </FieldLabel>
                          <Input
                            id={`dr-file-name-${file.id}`}
                            className="font-mono text-xs"
                            placeholder="OpenGent-1.2.0-arm64.dmg"
                            aria-invalid={submitted && !v.name}
                            value={file.name}
                            onChange={(e) => updateFile(file.id, { name: e.target.value })}
                          />
                          {submitted && !v.name ? (
                            <FieldError>
                              {v.duplicate
                                ? t("platform:desktop.validation.fileNameDuplicate")
                                : t("platform:desktop.validation.fileName")}
                            </FieldError>
                          ) : null}
                        </Field>
                        <Field data-invalid={submitted && !v.size}>
                          <FieldLabel htmlFor={`dr-file-size-${file.id}`}>
                            {t("platform:desktop.fileSize")}
                          </FieldLabel>
                          <Input
                            id={`dr-file-size-${file.id}`}
                            inputMode="numeric"
                            className="tabular-nums"
                            placeholder="123456"
                            aria-invalid={submitted && !v.size}
                            value={file.sizeText}
                            onChange={(e) => updateFile(file.id, { sizeText: e.target.value })}
                          />
                          {submitted && !v.size ? (
                            <FieldError>{t("platform:desktop.validation.fileSize")}</FieldError>
                          ) : null}
                        </Field>
                      </div>
                      {files.length > 1 ? (
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          className="mt-6 text-muted-foreground hover:text-destructive"
                          aria-label={t("common:actions.delete")}
                          onClick={() => setFiles((prev) => prev.filter((x) => x.id !== file.id))}
                        >
                          <Trash2Icon />
                        </Button>
                      ) : null}
                    </div>
                    <Field data-invalid={submitted && !v.sha512}>
                      <FieldLabel htmlFor={`dr-file-sha512-${file.id}`}>
                        {t("platform:desktop.fileSha512")}
                      </FieldLabel>
                      <Input
                        id={`dr-file-sha512-${file.id}`}
                        className="font-mono text-xs"
                        aria-invalid={submitted && !v.sha512}
                        value={file.sha512}
                        onChange={(e) => updateFile(file.id, { sha512: e.target.value })}
                      />
                      {submitted && !v.sha512 ? (
                        <FieldError>{t("platform:desktop.validation.fileSha512")}</FieldError>
                      ) : null}
                    </Field>
                  </div>
                );
              })}
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                disabled={create.isPending}
                onClick={guard.requestClose}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button type="submit" disabled={create.isPending}>
                {create.isPending ? <Spinner data-icon="inline-start" /> : null}
                {t("platform:desktop.register")}
              </Button>
            </DialogFooter>
          </FieldGroup>
        </form>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
