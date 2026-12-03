import { type QueryKey, useQuery } from "@tanstack/react-query";
import { FileArchiveIcon } from "lucide-react";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import { createVersion, type GitSource } from "~/features/capabilities/api";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { formatBytes } from "~/lib/format";
import { cn } from "~/lib/utils";

const MAX_ZIP = 10 * 1024 * 1024;
const NONE = "__none__";

type VersionDialogProps = {
  tenant: string;
  kind: "skill" | "plugin";
  id: string;
  name: string;
  invalidate: QueryKey[];
  onClose: () => void;
  /** 上传成功后（插件进入审查）。 */
  onCreated?: (version: unknown) => void;
};

/**
 * 上传新版本（需求文档 §9.8）：zip（≤ 10 MB）或 Git 来源（HTTPS，分支 / 标签或固定提交、子目录，私有仓库用平台密钥）。
 * 平台登记时拉取并计算 SHA-256；Skill 新版本立即生效，插件需要审查确认。
 */
export function VersionDialog({
  tenant,
  kind,
  id,
  name,
  invalidate,
  onClose,
  onCreated,
}: VersionDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [mode, setMode] = useState<"zip" | "git">("zip");
  const [file, setFile] = useState<File | null>(null);
  const [git, setGit] = useState<GitSource>({ url: "" });
  const [error, setError] = useState<unknown>(null);
  const [dragging, setDragging] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const secrets = useQuery({
    ...secretsQuery(tenant, { scope: "tenant" }),
    enabled: mode === "git",
  });
  const tooBig = file !== null && file.size > MAX_ZIP;
  const gitValid = /^https:\/\/\S+$/.test(git.url);
  const valid = mode === "zip" ? file !== null && !tooBig : gitValid;
  const upload = useApiMutation({
    mutationFn: () =>
      createVersion(
        kind,
        id,
        mode === "zip" ? { kind: "zip", file: file! } : { kind: "git", source: clean(git) },
      ),
    invalidate,
    success:
      kind === "skill" ? t("capabilities:version.published") : t("capabilities:version.uploaded"),
    onSuccess: (v) => {
      onClose();
      onCreated?.(v);
    },
  });
  const set = (patch: Partial<GitSource>) => setGit({ ...git, ...patch });
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:version.title", { name })}</DialogTitle>
          <DialogDescription>{t(`capabilities:version.description.${kind}`)}</DialogDescription>
        </DialogHeader>
        {error ? <ErrorAlert error={error} /> : null}
        <Tabs value={mode} onValueChange={(v) => setMode(v as "zip" | "git")}>
          <TabsList className="w-full">
            <TabsTrigger value="zip">{t("capabilities:version.zip")}</TabsTrigger>
            <TabsTrigger value="git">{t("capabilities:version.git")}</TabsTrigger>
          </TabsList>
          <TabsContent value="zip" className="pt-4">
            <FieldGroup>
              <Field data-invalid={tooBig}>
                <input
                  ref={input}
                  type="file"
                  accept=".zip,application/zip"
                  className="sr-only"
                  aria-label={t("capabilities:version.chooseZip")}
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
                    {file ? file.name : t("capabilities:version.chooseZip")}
                  </span>
                  {file ? (
                    <span className="text-xs text-muted-foreground">{formatBytes(file.size)}</span>
                  ) : null}
                </button>
                <FieldDescription>{t(`capabilities:version.zipHelp.${kind}`)}</FieldDescription>
                {tooBig ? <FieldError>{t("capabilities:version.tooBig")}</FieldError> : null}
              </Field>
            </FieldGroup>
          </TabsContent>
          <TabsContent value="git" className="pt-4">
            <FieldGroup>
              <Field data-invalid={git.url !== "" && !gitValid}>
                <FieldLabel htmlFor="git-url">{t("capabilities:version.url")}</FieldLabel>
                <Input
                  id="git-url"
                  className="font-mono"
                  placeholder="https://github.com/acme/skills.git"
                  value={git.url}
                  onChange={(e) => set({ url: e.target.value.trim() })}
                />
                <FieldDescription>{t("capabilities:version.urlHelp")}</FieldDescription>
              </Field>
              <div className="grid grid-cols-2 gap-3">
                <Field>
                  <FieldLabel htmlFor="git-ref">{t("capabilities:version.ref")}</FieldLabel>
                  <Input
                    id="git-ref"
                    className="font-mono"
                    placeholder="main"
                    value={git.ref ?? ""}
                    onChange={(e) => set({ ref: e.target.value })}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="git-commit">{t("capabilities:version.commit")}</FieldLabel>
                  <Input
                    id="git-commit"
                    className="font-mono"
                    value={git.commit ?? ""}
                    onChange={(e) => set({ commit: e.target.value })}
                  />
                </Field>
              </div>
              <div className="grid grid-cols-2 gap-3">
                <Field>
                  <FieldLabel htmlFor="git-path">{t("capabilities:version.path")}</FieldLabel>
                  <Input
                    id="git-path"
                    className="font-mono"
                    placeholder="skills/review"
                    value={git.path ?? ""}
                    onChange={(e) => set({ path: e.target.value })}
                  />
                </Field>
                {kind === "plugin" ? (
                  <Field>
                    <FieldLabel htmlFor="git-plugin">{t("capabilities:version.plugin")}</FieldLabel>
                    <Input
                      id="git-plugin"
                      className="font-mono"
                      value={git.plugin ?? ""}
                      onChange={(e) => set({ plugin: e.target.value })}
                    />
                  </Field>
                ) : null}
              </div>
              <Field>
                <FieldLabel>{t("capabilities:version.token")}</FieldLabel>
                <OptionSelect
                  label={t("capabilities:version.token")}
                  value={git.secret_id ?? NONE}
                  options={[
                    { value: NONE, label: t("capabilities:version.public") },
                    ...(secrets.data?.items ?? []).map((s) => ({ value: s.id, label: s.name })),
                  ]}
                  onChange={(v) => set({ secret_id: v === NONE ? undefined : v })}
                />
              </Field>
            </FieldGroup>
          </TabsContent>
        </Tabs>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!valid || upload.isPending}
            onClick={() => {
              setError(null);
              upload.mutate(undefined, { onError: setError });
            }}
          >
            {upload.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:version.submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function clean(g: GitSource): GitSource {
  return Object.fromEntries(
    Object.entries(g).filter(([, v]) => v !== undefined && v !== ""),
  ) as GitSource;
}
