import { type QueryKey, useMutation, useQuery } from "@tanstack/react-query";
import { FileArchiveIcon, SearchIcon } from "~/components/icons";
import { useRef, useState } from "react";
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "~/components/ui/tabs";
import {
  createVersion,
  type GitSource,
  mcpQuery,
  type ProbeSkillCandidate,
  probeSkillSource,
} from "~/features/capabilities/api";
import { filterGitTokenSecrets, gatewayMcpSecretIds } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { formatBytes } from "~/lib/format";
import { cn } from "~/lib/utils";

const MAX_ZIP = 10 * 1024 * 1024;
const NONE = "__none__";
const PICK_CANDIDATE = "__pick__";

type VersionDialogProps = {
  tenant: string;
  projectId?: string;
  kind: "skill" | "plugin";
  id: string;
  name: string;
  invalidate: QueryKey[];
  onClose: () => void;
  onCreated?: (version: unknown) => void;
};

export function VersionDialog({
  tenant,
  projectId,
  kind,
  id,
  name,
  invalidate,
  onClose,
  onCreated,
}: VersionDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const scope = projectId ? "project" : "tenant";
  const [mode, setMode] = useState<"zip" | "git">("zip");
  const [file, setFile] = useState<File | null>(null);
  const [git, setGit] = useState<GitSource>({ url: "" });
  const [quickInput, setQuickInput] = useState("");
  const [probedCandidates, setProbedCandidates] = useState<ProbeSkillCandidate[]>([]);
  const [pickedCandidate, setPickedCandidate] = useState<string>("");
  const [error, setError] = useState<unknown>(null);
  const [dragging, setDragging] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  const secrets = useQuery({
    ...secretsQuery(tenant, {}),
    enabled: mode === "git",
  });
  const mcps = useQuery({
    ...mcpQuery(tenant, projectId),
    enabled: mode === "git",
  });
  const gitSecretOptions = filterGitTokenSecrets(secrets.data?.items, {
    scope,
    projectId,
    preserveId: git.secret_id,
    excludeIds: gatewayMcpSecretIds(mcps.data?.items),
  });

  const probe = useMutation({
    mutationFn: () =>
      probeSkillSource({
        tenant,
        kind: "git",
        scope,
        projectId,
        source: quickInput.trim(),
        secretId: git.secret_id,
      }),
    onMutate: () => setError(null),
    onSuccess: (res) => {
      setProbedCandidates(res.candidates);
      const exact = res.candidates.find(
        (c) =>
          c.suggested_name.toLowerCase() === name.toLowerCase() ||
          c.name.toLowerCase() === name.toLowerCase(),
      );
      const picked = exact ?? (res.candidates.length === 1 ? res.candidates[0] : undefined);
      setPickedCandidate(picked ? picked.path : "");
      setGit((prev) => ({
        ...prev,
        url: res.source.url ?? prev.url,
        ref: res.source.ref ?? prev.ref,
        commit: res.source.commit ?? prev.commit,
        path: picked ? (picked.path === "." ? "" : picked.path) : "",
      }));
    },
    onError: setError,
  });

  const tooBig = file !== null && file.size > MAX_ZIP;
  const gitValid =
    /^https:\/\/\S+$/.test(git.url) &&
    !(
      kind === "skill" &&
      probedCandidates.length > 1 &&
      pickedCandidate === "" &&
      !(git.path ?? "").trim()
    );
  const valid = mode === "zip" ? file !== null && !tooBig : gitValid;
  const upload = useApiMutation({
    mutationFn: () =>
      createVersion(
        tenant,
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
    toastError: false,
  });
  const set = (patch: Partial<GitSource>) => setGit({ ...git, ...patch });
  const dirty =
    file !== null ||
    quickInput.trim() !== "" ||
    git.url.trim() !== "" ||
    Boolean(git.ref?.trim()) ||
    Boolean(git.commit?.trim()) ||
    Boolean(git.path?.trim()) ||
    Boolean(git.plugin?.trim()) ||
    Boolean(git.secret_id);
  const guard = useDirtyGuard({ dirty, blocked: upload.isPending, onClose });
  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:version.title", { name })}</DialogTitle>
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
            <div className="max-h-[60vh] overflow-y-auto pr-1">
              <FieldGroup>
                {kind === "skill" ? (
                  <Field>
                    <FieldLabel htmlFor="git-quick-probe">
                      {t("capabilities:version.quickProbeLabel")}
                    </FieldLabel>
                    <div className="flex gap-2">
                      <Input
                        id="git-quick-probe"
                        className="flex-1 font-mono text-xs"
                        placeholder={t("capabilities:skill.import.urlPlaceholder")}
                        value={quickInput}
                        disabled={probe.isPending || upload.isPending}
                        onChange={(e) => setQuickInput(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === "Enter" && quickInput.trim() && !probe.isPending) {
                            e.preventDefault();
                            probe.mutate();
                          }
                        }}
                      />
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        disabled={!quickInput.trim() || probe.isPending || upload.isPending}
                        onClick={() => probe.mutate()}
                      >
                        {probe.isPending ? (
                          <Spinner data-icon="inline-start" />
                        ) : (
                          <SearchIcon data-icon="inline-start" />
                        )}
                        {t("capabilities:version.quickProbeAction")}
                      </Button>
                    </div>
                    <FieldDescription>{t("capabilities:version.quickProbeHelp")}</FieldDescription>
                  </Field>
                ) : null}

                {kind === "skill" && probedCandidates.length > 1 ? (
                  <Field>
                    <FieldLabel>{t("capabilities:version.pickCandidate")}</FieldLabel>
                    <OptionSelect
                      label={t("capabilities:version.pickCandidate")}
                      value={pickedCandidate || PICK_CANDIDATE}
                      options={[
                        ...(pickedCandidate === ""
                          ? [
                              {
                                value: PICK_CANDIDATE,
                                label: t("capabilities:version.pickCandidate"),
                              },
                            ]
                          : []),
                        ...probedCandidates.map((c) => ({
                          value: c.path,
                          label: `${c.name || c.suggested_name} (${c.path})`,
                        })),
                      ]}
                      onChange={(v) => {
                        if (v === PICK_CANDIDATE) return;
                        setPickedCandidate(v);
                        set({ path: v === "." ? "" : v });
                      }}
                    />
                  </Field>
                ) : null}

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
                      <FieldLabel htmlFor="git-plugin">
                        {t("capabilities:version.plugin")}
                      </FieldLabel>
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
                      ...gitSecretOptions.map((s) => ({ value: s.id, label: s.name })),
                    ]}
                    onChange={(v) => set({ secret_id: v === NONE ? undefined : v })}
                  />
                </Field>
              </FieldGroup>
            </div>
          </TabsContent>
        </Tabs>
        <DialogFooter>
          <Button variant="outline" disabled={upload.isPending} onClick={guard.requestClose}>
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
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}

function clean(g: GitSource): GitSource {
  return Object.fromEntries(
    Object.entries(g).filter(([, v]) => v !== undefined && v !== ""),
  ) as GitSource;
}
