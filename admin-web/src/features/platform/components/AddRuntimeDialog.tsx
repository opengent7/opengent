import { useQueryClient } from "@tanstack/react-query";
import { ChevronDownIcon, ChevronRightIcon, TriangleAlertIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { AdvancedSection } from "~/components/AdvancedSection";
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
  FieldLegend,
  FieldSet,
} from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Textarea } from "~/components/ui/textarea";
import { platformKeys } from "~/features/platform/api";
import {
  missingTrustedIssuer,
  RUNTIME_FEATURES,
  runtimeFeatureKey,
  type RuntimeFeature,
} from "~/features/platform/runtimeFeatures";
import {
  isValidRuntimeVersion,
  parseOfflineManifest,
  RUNTIME_IMAGE_RE,
  RUNTIME_VERSION_RE,
} from "~/features/platform/runtimeManifest";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";

type AddRuntimeDialogProps = { onClose: () => void };

export function AddRuntimeDialog({ onClose }: AddRuntimeDialogProps) {
  const { t } = useTranslation(["platform", "common"]);
  const queryClient = useQueryClient();
  const [mode, setMode] = useState<"auto" | "manual">("auto");
  const [showOffline, setShowOffline] = useState(false);
  const [image, setImage] = useState("");
  const [versionOverride, setVersionOverride] = useState("");
  const [manifestText, setManifestText] = useState("");
  const [skipAutoVerify, setSkipAutoVerify] = useState(false);

  const [manual, setManual] = useState({
    version: "",
    t3_version: "",
    runtime_agent_version: "",
    min_client_version: "",
  });
  const [features, setFeatures] = useState<RuntimeFeature[]>([]);
  const [publishNow, setPublishNow] = useState(false);
  const [createdVersion, setCreatedVersion] = useState<string | null>(null);

  const imageOk = RUNTIME_IMAGE_RE.test(image);
  const activeVersionOverride = showOffline ? versionOverride : "";
  const activeManifest = showOffline ? parseOfflineManifest(manifestText) : { ok: true as const };
  const activeSkipAutoVerify = showOffline ? skipAutoVerify : false;
  const overrideOk = activeVersionOverride === "" || isValidRuntimeVersion(activeVersionOverride);
  const autoValid = imageOk && overrideOk && activeManifest.ok;
  const manualVersionOk = isValidRuntimeVersion(manual.version);
  const manualT3Ok = RUNTIME_VERSION_RE.test(manual.t3_version.trim());
  const manualAgentOk =
    manual.runtime_agent_version === "" || RUNTIME_VERSION_RE.test(manual.runtime_agent_version);
  const manualMinClientOk =
    manual.min_client_version === "" || RUNTIME_VERSION_RE.test(manual.min_client_version);
  const manualValid =
    manualVersionOk && imageOk && manualT3Ok && manualAgentOk && manualMinClientOk;

  const registerFromImage = useApiMutation({
    mutationFn: () =>
      api.runtimes.registerFromImage({
        body: {
          image,
          version: activeVersionOverride || undefined,
          manifest: activeManifest.ok ? activeManifest.value : undefined,
          auto_verify: activeSkipAutoVerify ? false : undefined,
        },
      }),
    invalidate: [platformKeys.runtimes()],
    success: (res) => {
      if (!res.created) {
        return t("platform:runtimes.alreadyRegistered", { version: res.runtime.version });
      }
      if (res.verification_id) {
        return t("platform:runtimes.autoRegisteredAndVerifying", { version: res.runtime.version });
      }
      return t("platform:runtimes.autoRegistered", { version: res.runtime.version });
    },
    onSuccess: onClose,
    toastError: false,
  });

  const addManual = useApiMutation({
    mutationFn: async () => {
      let versionToPublish = createdVersion;
      if (!versionToPublish) {
        const created = await api.runtimes.create({
          body: {
            version: manual.version,
            image,
            t3_version: manual.t3_version.trim(),
            runtime_agent_version: manual.runtime_agent_version || undefined,
            min_client_version: manual.min_client_version || undefined,
            features: RUNTIME_FEATURES.filter((f) => features.includes(f)),
          },
        });
        versionToPublish = created.version;
        setCreatedVersion(created.version);
        void queryClient.invalidateQueries({ queryKey: platformKeys.runtimes() });
      }
      if (publishNow) {
        await api.runtimes.publish({ path: { runtime_version: versionToPublish } });
      }
      return versionToPublish;
    },
    invalidate: [platformKeys.runtimes()],
    success: publishNow
      ? t("platform:runtimes.addedAndPublished", { version: manual.version })
      : t("platform:runtimes.added", { version: manual.version }),
    onSuccess: onClose,
    toastError: false,
  });

  const creationLocked = createdVersion !== null;
  const fieldsDisabled = creationLocked || addManual.isPending;
  const autoDisabled = registerFromImage.isPending;
  const imageField = (
    <Field data-invalid={image !== "" && !imageOk}>
      <FieldLabel htmlFor="rt-image">{t("platform:runtimes.image")}</FieldLabel>
      <Input
        id="rt-image"
        className="font-mono"
        placeholder="registry.example.com/opengent/runtime@sha256:…"
        disabled={mode === "auto" ? autoDisabled : fieldsDisabled}
        value={image}
        onChange={(e) => setImage(e.target.value.trim())}
      />
      <FieldDescription>{t("platform:runtimes.imageHelp")}</FieldDescription>
      {image !== "" && !imageOk ? (
        <FieldError>{t("platform:runtimes.imageInvalid")}</FieldError>
      ) : null}
    </Field>
  );

  const renderFeatureCheckbox = (feature: RuntimeFeature) => {
    const key = runtimeFeatureKey(feature);
    if (!key) return null;
    return (
      <Field key={feature} orientation="horizontal">
        <Checkbox
          id={`rt-feature-${key}`}
          disabled={fieldsDisabled}
          checked={features.includes(feature)}
          onCheckedChange={(checked) =>
            setFeatures(checked ? [...features, feature] : features.filter((f) => f !== feature))
          }
        />
        <FieldContent>
          <FieldLabel htmlFor={`rt-feature-${key}`}>
            {t(`platform:runtimes.features.items.${key}.label`)}
            <span aria-hidden className="font-mono font-normal text-muted-foreground">
              {feature}
            </span>
          </FieldLabel>
          <FieldDescription>{t(`platform:runtimes.features.items.${key}.help`)}</FieldDescription>
        </FieldContent>
      </Field>
    );
  };

  const manualField = (k: keyof typeof manual, label: string, placeholder?: string) => (
    <Field>
      <FieldLabel htmlFor={`rt-${k}`}>{label}</FieldLabel>
      <Input
        id={`rt-${k}`}
        className="font-mono"
        placeholder={placeholder}
        disabled={fieldsDisabled}
        value={manual[k]}
        onChange={(e) => setManual({ ...manual, [k]: e.target.value.trim() })}
      />
    </Field>
  );

  const submitting = mode === "auto" ? registerFromImage.isPending : addManual.isPending;
  const activeError = mode === "auto" ? registerFromImage.error : addManual.error;
  const canSubmit = mode === "auto" ? autoValid : creationLocked || manualValid;
  const dirty =
    !creationLocked &&
    (image !== "" ||
      versionOverride !== "" ||
      manifestText !== "" ||
      manual.version !== "" ||
      manual.t3_version !== "" ||
      manual.runtime_agent_version !== "" ||
      manual.min_client_version !== "");
  const guard = useDirtyGuard({ dirty, blocked: submitting, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("platform:runtimes.add")}</DialogTitle>
        </DialogHeader>
        {activeError ? <ErrorAlert error={activeError} /> : null}
        {mode === "auto" ? (
          <FieldGroup>
            <p className="text-xs text-muted-foreground">
              {t("platform:runtimes.autoRegisterHint")}
            </p>
            {imageField}
            <div>
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="-ml-2 h-8 text-xs text-muted-foreground"
                aria-expanded={showOffline}
                disabled={autoDisabled}
                onClick={() => setShowOffline((v) => !v)}
              >
                {showOffline ? (
                  <ChevronDownIcon data-icon="inline-start" />
                ) : (
                  <ChevronRightIcon data-icon="inline-start" />
                )}
                {t("platform:runtimes.offlineOptionsToggle")}
              </Button>
            </div>
            {showOffline ? (
              <>
                <Field data-invalid={versionOverride !== "" && !overrideOk}>
                  <FieldLabel htmlFor="rt-version-override">
                    {t("platform:runtimes.versionOverride")}
                  </FieldLabel>
                  <Input
                    id="rt-version-override"
                    className="font-mono"
                    placeholder="v0.4.0"
                    disabled={autoDisabled}
                    value={versionOverride}
                    onChange={(e) => setVersionOverride(e.target.value.trim())}
                  />
                  <FieldDescription>{t("platform:runtimes.versionOverrideHelp")}</FieldDescription>
                </Field>
                <Field data-invalid={!activeManifest.ok}>
                  <FieldLabel htmlFor="rt-manifest-json">
                    {t("platform:runtimes.manifestJson")}
                  </FieldLabel>
                  <Textarea
                    id="rt-manifest-json"
                    rows={5}
                    className="font-mono text-xs"
                    placeholder='{"schema":1,"version":"v0.4.0","t3_version":"0.1.15","features":["trusted_issuer"]}'
                    disabled={autoDisabled}
                    value={manifestText}
                    onChange={(e) => setManifestText(e.target.value)}
                  />
                  <FieldDescription>{t("platform:runtimes.manifestJsonHelp")}</FieldDescription>
                  {!activeManifest.ok ? (
                    <div className="flex flex-col gap-1" data-testid="manifest-validation-hints">
                      <FieldError>{t("platform:runtimes.manifestJsonInvalid")}</FieldError>
                      <ul className="list-disc pl-4 text-xs text-destructive">
                        {activeManifest.issues.map((issue) => (
                          <li key={issue.code}>
                            {issue.code === "syntax"
                              ? t("platform:runtimes.manifestErrors.syntax", {
                                  detail: issue.detail,
                                })
                              : t(`platform:runtimes.manifestErrors.${issue.code}`)}
                          </li>
                        ))}
                      </ul>
                    </div>
                  ) : null}
                </Field>
                <Field orientation="horizontal">
                  <Checkbox
                    id="rt-skip-auto-verify"
                    disabled={autoDisabled}
                    checked={skipAutoVerify}
                    onCheckedChange={(checked) => setSkipAutoVerify(checked === true)}
                  />
                  <FieldContent>
                    <FieldLabel htmlFor="rt-skip-auto-verify">
                      {t("platform:runtimes.skipAutoVerify")}
                    </FieldLabel>
                    <FieldDescription>{t("platform:runtimes.skipAutoVerifyHelp")}</FieldDescription>
                  </FieldContent>
                </Field>
              </>
            ) : null}
            <div>
              <Button
                type="button"
                variant="link"
                size="sm"
                className="h-auto p-0 text-xs text-muted-foreground"
                disabled={submitting}
                onClick={() => setMode("manual")}
              >
                {t("platform:runtimes.switchToManual")}
              </Button>
            </div>
          </FieldGroup>
        ) : (
          <FieldGroup>
            <div className="flex items-center justify-between gap-2">
              <p className="text-xs text-muted-foreground">
                {t("platform:runtimes.manualFallbackHint")}
              </p>
              <Button
                type="button"
                variant="link"
                size="sm"
                className="h-auto shrink-0 p-0 text-xs"
                disabled={submitting || creationLocked}
                onClick={() => setMode("auto")}
              >
                {t("platform:runtimes.switchToAuto")}
              </Button>
            </div>
            {creationLocked ? (
              <Alert>
                <TriangleAlertIcon />
                <AlertDescription>
                  {t("platform:runtimes.retryPublishNotice", { version: createdVersion })}
                </AlertDescription>
              </Alert>
            ) : null}
            <div className="grid grid-cols-2 gap-3">
              {manualField("version", t("platform:runtimes.version"), "0.4.0")}
              {manualField("t3_version", t("platform:runtimes.t3"), "0.0.46")}
            </div>
            {imageField}
            <div className="grid grid-cols-2 gap-3">
              {manualField("runtime_agent_version", t("platform:runtimes.agentVersion"))}
              {manualField("min_client_version", t("platform:runtimes.minClient"))}
            </div>
            <FieldSet>
              <FieldLegend variant="label">{t("platform:runtimes.features.label")}</FieldLegend>
              <FieldDescription>{t("platform:runtimes.features.help")}</FieldDescription>
              {RUNTIME_FEATURES.filter((f) => f !== "agent-packages").map(renderFeatureCheckbox)}
              <AdvancedSection
                title={t("platform:runtimes.features.deprecatedTitle")}
                description={t("platform:runtimes.features.deprecatedDescription")}
                defaultOpen={features.includes("agent-packages")}
              >
                {renderFeatureCheckbox("agent-packages")}
              </AdvancedSection>
              {missingTrustedIssuer(features) ? (
                <Alert>
                  <TriangleAlertIcon />
                  <AlertDescription>
                    {t("platform:runtimes.features.mcpNeedsTrustedIssuer")}
                  </AlertDescription>
                </Alert>
              ) : null}
            </FieldSet>
            <Field orientation="horizontal">
              <Checkbox
                id="rt-publish-now"
                disabled={fieldsDisabled}
                checked={publishNow}
                onCheckedChange={(checked) => setPublishNow(checked === true)}
              />
              <FieldContent>
                <FieldLabel htmlFor="rt-publish-now">
                  {t("platform:runtimes.publishNow")}
                </FieldLabel>
                <FieldDescription>{t("platform:runtimes.publishNowHelp")}</FieldDescription>
              </FieldContent>
            </Field>
          </FieldGroup>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={submitting} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!canSubmit || submitting}
            onClick={() => (mode === "auto" ? registerFromImage.mutate() : addManual.mutate())}
          >
            {submitting ? <Spinner data-icon="inline-start" /> : null}
            {mode === "auto"
              ? t("platform:runtimes.registerFromImage")
              : creationLocked
                ? t("platform:runtimes.retryPublish")
                : t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
