import type { components } from "@opengent/sdk";
import { useQueryClient } from "@tanstack/react-query";
import { InfoIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import {
  BINARY_PLATFORMS,
  type BinaryPlatform,
  type BinaryRow,
  buildPackages,
  type PackagesForm,
} from "~/features/agents/packages";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { catalogKeys } from "~/features/platform/api";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type Agent = components["schemas"]["AgentDefinition"];
type Runtime = components["schemas"]["RuntimeVersion"];

const SEMVER_RE = /^\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$/;
const EMPTY_ROW: BinaryRow = { url: "", checksum: "", command: "" };
const MAX_RUNTIME_SUGGESTIONS = 50;

function selectRuntimeSuggestions(options: readonly string[], query: string): readonly string[] {
  if (options.length <= MAX_RUNTIME_SUGGESTIONS) return options;
  const needle = query.trim().toLowerCase();
  if (!needle) return options.slice(0, MAX_RUNTIME_SUGGESTIONS);
  const prefix: string[] = [];
  const contains: string[] = [];
  for (const opt of options) {
    const lower = opt.toLowerCase();
    if (lower.startsWith(needle)) {
      prefix.push(opt);
      if (prefix.length >= MAX_RUNTIME_SUGGESTIONS) return prefix;
    } else if (
      prefix.length + contains.length < MAX_RUNTIME_SUGGESTIONS &&
      lower.includes(needle)
    ) {
      contains.push(opt);
    }
  }
  return prefix.concat(contains).slice(0, MAX_RUNTIME_SUGGESTIONS);
}

export type AddAgentVersionDialogProps = {
  agent: Agent;
  runtimes: Runtime[];
  defaultAttachPackages: boolean;
  onClose: () => void;
};

export function AddAgentVersionDialog({
  agent,
  runtimes,
  defaultAttachPackages,
  onClose,
}: AddAgentVersionDialogProps) {
  const { t } = useTranslation(["platform", "agents", "common"]);
  const queryClient = useQueryClient();
  const acp = agent.kind === "acp";
  const npmPackage = agent.acp?.npm_package ?? agent.npm_package;
  const binaryOnly = !acp && !npmPackage;
  const [version, setVersion] = useState("");
  const [runtime, setRuntime] = useState("");
  const [publishStable, setPublishStable] = useState(false);
  const [attachPackages, setAttachPackages] = useState(acp || defaultAttachPackages);
  const [dist, setDist] = useState<PackagesForm["kind"]>(
    binaryOnly || !npmPackage ? "binary" : "npm",
  );
  const [npm, setNpm] = useState("");
  const [npmTouched, setNpmTouched] = useState(false);
  const [integrity, setIntegrity] = useState("");
  const [binary, setBinary] = useState<Record<BinaryPlatform, BinaryRow>>({
    "linux-x64": EMPTY_ROW,
    "linux-arm64": EMPTY_ROW,
  });
  const [stepDone, setStepDone] = useState<{
    version: string;
    created: boolean;
    verified: boolean;
  } | null>(null);

  const effectiveDist: PackagesForm["kind"] = binaryOnly ? "binary" : dist;
  const validVersion = version.length > 0 && version.length <= 64 && SEMVER_RE.test(version);
  const npmSpec = npmTouched ? npm : npmPackage && version ? `${npmPackage}@${version}` : npm;
  const includePackages = acp || attachPackages;
  const packages = includePackages
    ? buildPackages(
        effectiveDist === "npm"
          ? { kind: "npm", npm: npmSpec, integrity }
          : { kind: "binary", binary },
        version,
        npmPackage,
      )
    : undefined;
  const hasPackageInput =
    npmTouched ||
    integrity !== "" ||
    BINARY_PLATFORMS.some(
      (p) => binary[p].url !== "" || (binary[p].checksum ?? "") !== "" || binary[p].command !== "",
    );
  const valid = validVersion && (packages === undefined || packages.ok);
  const setRow = (platform: BinaryPlatform, field: keyof BinaryRow, value: string) =>
    setBinary((b) => ({ ...b, [platform]: { ...b[platform], [field]: value.trim() } }));

  const invalidateVersionViews = () => {
    void queryClient.invalidateQueries({ queryKey: catalogKeys.versions(agent.key) });
    void queryClient.invalidateQueries({ queryKey: catalogKeys.resolutionPreviewAll(agent.key) });
  };

  const add = useApiMutation({
    mutationFn: async () => {
      let progress = stepDone?.created ? stepDone : { version, created: false, verified: false };
      if (!progress.created) {
        await api.agents.createVersion({
          path: { agent: agent.key },
          body: {
            version: progress.version,
            compatible_runtime: runtime || undefined,
            packages: packages?.ok ? packages.value : undefined,
          },
        });
        progress = { ...progress, created: true };
        setStepDone(progress);
        invalidateVersionViews();
      }
      if (!acp && publishStable) {
        if (!progress.verified) {
          await api.agents.verifyVersion({
            path: { agent: agent.key, version: progress.version },
          });
          progress = { ...progress, verified: true };
          setStepDone(progress);
          invalidateVersionViews();
        }
        await api.agents.publishVersion({
          path: { agent: agent.key, version: progress.version },
          body: { channel: "stable" },
        });
      }
    },
    invalidate: [catalogKeys.versions(agent.key), catalogKeys.resolutionPreviewAll(agent.key)],
    success:
      !acp && publishStable
        ? t("platform:agents.addedAndPublished", { version })
        : t("platform:agents.added", { version }),
    onSuccess: onClose,
    toastError: false,
  });

  const runtimeOptions = runtimes
    .filter((r) => r.status === "published" || r.status === "testing")
    .map((r) => `>=${r.version.replace(/^v/, "")}`);
  const suggestedRuntimes = selectRuntimeSuggestions(runtimeOptions, runtime);
  const runtimeListId = `agent-runtime-list-${agent.key}`;

  const creationLocked = Boolean(stepDone?.created);
  const fieldsDisabled = creationLocked || add.isPending;
  const dirty =
    !creationLocked &&
    (version !== "" ||
      runtime !== "" ||
      npm !== "" ||
      integrity !== "" ||
      BINARY_PLATFORMS.some(
        (p) =>
          binary[p].url !== "" || (binary[p].checksum ?? "") !== "" || binary[p].command !== "",
      ));
  const guard = useDirtyGuard({ dirty, blocked: add.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent
        className={
          includePackages
            ? "max-h-[85vh] overflow-y-auto sm:max-w-xl"
            : "max-h-[85vh] overflow-y-auto sm:max-w-md"
        }
      >
        <DialogHeader>
          <DialogTitle>
            {t("platform:agents.addVersionTitle", { name: agent.display_name })}
          </DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {add.error ? <ErrorAlert error={add.error} /> : null}
          {creationLocked ? (
            <Alert>
              <InfoIcon />
              <AlertDescription>
                {stepDone?.verified
                  ? t("platform:agents.retryPublishNotice", { version: stepDone.version })
                  : t("platform:agents.retryVerifyPublishNotice", { version: stepDone?.version })}
              </AlertDescription>
            </Alert>
          ) : null}
          <Field data-invalid={version !== "" && !validVersion}>
            <FieldLabel htmlFor="agent-version">{t("agents:fields.version")}</FieldLabel>
            <Input
              id="agent-version"
              className="font-mono"
              placeholder="2.1.340"
              disabled={fieldsDisabled}
              value={version}
              onChange={(e) => setVersion(e.target.value.trim())}
            />
            {version !== "" && !validVersion ? (
              <FieldDescription>{t("platform:agents.validation.semver")}</FieldDescription>
            ) : null}
          </Field>
          <Field>
            <FieldLabel htmlFor="agent-runtime">{t("agents:fields.runtime")}</FieldLabel>
            <Input
              id="agent-runtime"
              list={suggestedRuntimes.length > 0 ? runtimeListId : undefined}
              className="font-mono"
              placeholder=">=0.3.0"
              disabled={fieldsDisabled}
              value={runtime}
              onChange={(e) => setRuntime(e.target.value)}
            />
            {suggestedRuntimes.length > 0 ? (
              <datalist id={runtimeListId}>
                {suggestedRuntimes.map((opt) => (
                  <option key={opt} value={opt} />
                ))}
              </datalist>
            ) : null}
            <FieldDescription>{t("platform:agents.runtimeHelp")}</FieldDescription>
          </Field>
          {acp ? null : (
            <>
              <Field orientation="horizontal">
                <Checkbox
                  id="agent-publish-stable"
                  disabled={fieldsDisabled}
                  checked={publishStable}
                  onCheckedChange={(checked) => setPublishStable(checked === true)}
                />
                <FieldContent>
                  <FieldLabel htmlFor="agent-publish-stable">
                    {t("platform:agents.publishStableNow")}
                  </FieldLabel>
                  <FieldDescription>{t("platform:agents.publishStableNowHelp")}</FieldDescription>
                </FieldContent>
              </Field>
              <Field orientation="horizontal">
                <Checkbox
                  id="agent-attach-packages"
                  disabled={fieldsDisabled}
                  checked={attachPackages}
                  onCheckedChange={(checked) => setAttachPackages(checked === true)}
                />
                <FieldContent>
                  <FieldLabel htmlFor="agent-attach-packages">
                    {t("platform:agents.packages.optionalToggle")}
                  </FieldLabel>
                  <FieldDescription>
                    {t("platform:agents.packages.optionalToggleHelp")}
                  </FieldDescription>
                </FieldContent>
              </Field>
            </>
          )}
          {includePackages ? (
            <>
              <Field>
                <FieldLabel>{t("platform:agents.packages.distribution")}</FieldLabel>
                <OptionSelect
                  label={t("platform:agents.packages.distribution")}
                  disabled={fieldsDisabled || binaryOnly}
                  value={effectiveDist}
                  options={[
                    ...(binaryOnly
                      ? []
                      : [{ value: "npm", label: t("platform:agents.packages.npm") }]),
                    { value: "binary", label: t("platform:agents.packages.binary") },
                  ]}
                  onChange={(v) => setDist(v === "npm" ? "npm" : "binary")}
                />
                {binaryOnly ? (
                  <FieldDescription>
                    {t("platform:runtimes.cliOverrides.binaryOnlyHint")}
                  </FieldDescription>
                ) : null}
              </Field>
              {effectiveDist === "npm" ? (
                <>
                  <Field>
                    <FieldLabel htmlFor="agent-npm">
                      {t("platform:agents.packages.npmSpec")}
                    </FieldLabel>
                    <Input
                      id="agent-npm"
                      className="font-mono"
                      disabled={fieldsDisabled}
                      placeholder={`${npmPackage ?? "package"}@${version || "x.y.z"}`}
                      value={npmSpec}
                      onChange={(e) => {
                        setNpmTouched(true);
                        setNpm(e.target.value.trim());
                      }}
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="agent-integrity">
                      {t("platform:agents.packages.integrity")}
                    </FieldLabel>
                    <Input
                      id="agent-integrity"
                      className="font-mono"
                      disabled={fieldsDisabled}
                      placeholder="sha512-…"
                      value={integrity}
                      onChange={(e) => setIntegrity(e.target.value.trim())}
                    />
                    <FieldDescription>
                      {t("platform:agents.packages.integrityHelp")}
                    </FieldDescription>
                  </Field>
                </>
              ) : (
                BINARY_PLATFORMS.map((platform) => (
                  <div key={platform} className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3">
                    <span className="font-mono text-xs font-medium text-foreground">
                      {platform}
                    </span>
                    <Field>
                      <FieldLabel htmlFor={`agent-bin-${platform}-url`}>
                        {t("platform:agents.packages.urlLabel")}
                      </FieldLabel>
                      <Input
                        id={`agent-bin-${platform}-url`}
                        className="font-mono"
                        disabled={fieldsDisabled}
                        placeholder="https://…"
                        aria-label={t("platform:agents.packages.url", { platform })}
                        value={binary[platform].url}
                        onChange={(e) => setRow(platform, "url", e.target.value)}
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor={`agent-bin-${platform}-checksum`}>
                        {t("platform:agents.packages.checksumLabel")}
                      </FieldLabel>
                      <Input
                        id={`agent-bin-${platform}-checksum`}
                        className="font-mono"
                        disabled={fieldsDisabled}
                        placeholder={t("platform:agents.packages.checksumPlaceholder")}
                        aria-label={t("platform:agents.packages.checksum", { platform })}
                        value={binary[platform].checksum ?? ""}
                        onChange={(e) => setRow(platform, "checksum", e.target.value)}
                      />
                    </Field>
                    <Field>
                      <FieldLabel htmlFor={`agent-bin-${platform}-command`}>
                        {t("platform:agents.packages.commandLabel")}
                      </FieldLabel>
                      <Input
                        id={`agent-bin-${platform}-command`}
                        className="font-mono"
                        disabled={fieldsDisabled}
                        placeholder={agent.key === "antigravity" ? "antigravity" : "bin/agent"}
                        aria-label={t("platform:agents.packages.command", { platform })}
                        value={binary[platform].command}
                        onChange={(e) => setRow(platform, "command", e.target.value)}
                      />
                    </Field>
                  </div>
                ))
              )}
              {packages && !packages.ok && (validVersion || hasPackageInput) ? (
                <FieldError>{t(`platform:agents.packages.errors.${packages.error}`)}</FieldError>
              ) : null}
            </>
          ) : null}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={add.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={(!creationLocked && !valid) || add.isPending}
            onClick={() => add.mutate()}
          >
            {add.isPending ? <Spinner data-icon="inline-start" /> : null}
            {creationLocked
              ? stepDone?.verified
                ? t("platform:agents.retryPublish")
                : t("platform:agents.retryVerifyPublish")
              : t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
