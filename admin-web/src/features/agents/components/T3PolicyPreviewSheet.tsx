import type { components } from "@opengent/sdk";
import { Autocomplete } from "@base-ui/react/autocomplete";
import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { isApiError } from "~/api/errors";
import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import {
  CircleCheckIcon,
  CopyIcon,
  LockIcon,
  RefreshCwIcon,
  TriangleAlertIcon,
} from "~/components/icons";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "~/components/ui/sheet";
import { Skeleton } from "~/components/ui/skeleton";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import { toast } from "~/components/ui/toast";
import { useCan } from "~/features/access/useCan";
import { tenantT3PolicyKeys } from "~/features/agents/api";
import { instancesQuery } from "~/features/instances/api";
import { McpLimitations, PolicyApplication } from "~/features/agents/components/PolicyApplication";

type UpdateTenantT3PolicyRequest = components["schemas"]["UpdateTenantT3PolicyRequest"];

type T3PolicyPreviewSheetProps = {
  tenant: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  draftPolicy?: UpdateTenantT3PolicyRequest;
  hasUnsavedChanges: boolean;
  draftValid: boolean;
};

type PreviewRequestState = {
  instanceId: string;
  includeDraft: boolean;
  nonce: number;
};

export const MAX_PREVIEW_BYTES = 16_384;
export const MAX_PREVIEW_LINES = 250;

export function truncateJsonPreview(json: string): { text: string; truncated: boolean } {
  let bytes = 0;
  let lines = 1;
  let lastNewlineCut = -1;
  let i = 0;
  while (i < json.length) {
    const cp = json.codePointAt(i)!;
    const codeUnits = cp > 0xffff ? 2 : 1;
    const utf8Bytes = cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4;
    if (cp === 0x0a) {
      if (lines >= MAX_PREVIEW_LINES) {
        return { text: json.slice(0, i), truncated: true };
      }
      if (bytes + 1 > MAX_PREVIEW_BYTES) {
        const cut = lastNewlineCut >= i / 2 ? lastNewlineCut : i;
        return { text: json.slice(0, cut), truncated: true };
      }
      lines++;
      bytes += 1;
      lastNewlineCut = i;
      i += 1;
      continue;
    }
    if (bytes + utf8Bytes > MAX_PREVIEW_BYTES) {
      const cut = lastNewlineCut >= i / 2 ? lastNewlineCut : i;
      return { text: json.slice(0, cut), truncated: true };
    }
    bytes += utf8Bytes;
    i += codeUnits;
  }
  return { text: json, truncated: false };
}

export function T3PolicyPreviewSheet({
  tenant,
  open,
  onOpenChange,
  draftPolicy,
  hasUnsavedChanges,
  draftValid,
}: T3PolicyPreviewSheetProps) {
  const { t } = useTranslation(["agents", "common"]);

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        data-testid="t3-policy-preview-sheet"
        className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-2xl"
      >
        <SheetHeader className="border-b px-6 py-4">
          <SheetTitle>{t("agents:t3Policy.preview.title")}</SheetTitle>
          <SheetDescription>{t("agents:t3Policy.preview.description")}</SheetDescription>
        </SheetHeader>

        <div className="flex flex-1 flex-col gap-4 overflow-y-auto px-6 py-5">
          {open ? (
            <T3PolicyPreviewPanel
              key={tenant}
              tenant={tenant}
              draftPolicy={draftPolicy}
              hasUnsavedChanges={hasUnsavedChanges}
              draftValid={draftValid}
            />
          ) : null}
        </div>
      </SheetContent>
    </Sheet>
  );
}

function T3PolicyPreviewPanel({
  tenant,
  draftPolicy,
  hasUnsavedChanges,
  draftValid,
}: Omit<T3PolicyPreviewSheetProps, "open" | "onOpenChange">) {
  const { t } = useTranslation(["agents", "common"]);
  const canViewInstances = useCan("instances.view");
  const [selectedId, setInstanceId] = useState("");
  const instanceId = canViewInstances ? selectedId : "";
  const [includeDraft, setIncludeDraft] = useState(hasUnsavedChanges && draftValid);
  const [fullJsonKey, setFullJsonKey] = useState<string | null>(null);
  const [request, setRequest] = useState<PreviewRequestState>(() => ({
    instanceId: "",
    includeDraft: hasUnsavedChanges && draftValid,
    nonce: 0,
  }));

  const instancesRes = useQuery({
    ...instancesQuery(tenant, {}),
    enabled: canViewInstances,
    retry: false,
  });
  const instanceSuggestions = (instancesRes.data?.items ?? []).map((inst) => ({
    id: inst.id,
    label: inst.name ? `${inst.name} (${inst.id})` : inst.id,
  }));
  const instanceIds = instanceSuggestions.map((item) => item.id);

  const previewQuery = useQuery({
    enabled: canViewInstances || !request.instanceId,
    queryKey: [
      ...tenantT3PolicyKeys.all(tenant),
      "preview",
      request.instanceId,
      request.includeDraft,
      request.includeDraft ? JSON.stringify(draftPolicy ?? null) : "",
      request.nonce,
    ],
    queryFn: ({ signal }) => {
      const body: components["schemas"]["PreviewTenantT3PolicyRequest"] = {
        ...(request.instanceId ? { instance_id: request.instanceId } : {}),
        ...(request.includeDraft && draftPolicy && draftValid ? { draft_policy: draftPolicy } : {}),
      };
      return api.agents.previewTenantT3Policy({
        headers: { "X-OpenGent-Tenant": tenant },
        signal,
        body,
      });
    },
    staleTime: 0,
    gcTime: 0,
    retry: false,
  });

  const runPreview = (nextInstanceId = instanceId, nextIncludeDraft = includeDraft) => {
    setRequest((prev) => ({
      instanceId: nextInstanceId.trim(),
      includeDraft: nextIncludeDraft && draftValid,
      nonce: prev.nonce + 1,
    }));
  };

  const result =
    request.instanceId === instanceId.trim() &&
    request.includeDraft === includeDraft &&
    previewQuery.isSuccess &&
    !previewQuery.isFetching
      ? previewQuery.data
      : undefined;
  const formattedJson = result ? JSON.stringify(result.policy_json, null, 2) : "";
  const resultKey = result ? `${result.effective_digest}:${request.nonce}` : "";
  const showFullJson = Boolean(resultKey) && fullJsonKey === resultKey;
  const jsonPreview = formattedJson
    ? truncateJsonPreview(formattedJson)
    : { text: "", truncated: false };

  const copyJson = async () => {
    if (!formattedJson) return;
    try {
      await navigator.clipboard.writeText(formattedJson);
      toast.add({ type: "success", title: t("agents:t3Policy.preview.copied") });
    } catch {
      toast.add({ type: "error", title: t("agents:t3Policy.preview.copyFailed") });
    }
  };

  return (
    <>
      <form
        className="flex flex-col gap-3 rounded-lg bg-muted/30 p-4"
        onSubmit={(e) => {
          e.preventDefault();
          runPreview(instanceId, includeDraft);
        }}
      >
        {canViewInstances ? (
          <Field>
            <FieldLabel htmlFor="t3-policy-preview-instance">
              {t("agents:t3Policy.preview.instanceLabel")}
            </FieldLabel>
            <div className="flex flex-wrap items-center gap-2">
              {instanceIds.length > 0 ? (
                <Autocomplete.Root
                  items={instanceIds}
                  value={instanceId}
                  openOnInputClick
                  onValueChange={(next) => setInstanceId(next)}
                >
                  <Autocomplete.Input
                    id="t3-policy-preview-instance"
                    placeholder={t("agents:t3Policy.preview.instancePlaceholder")}
                    render={<Input className="min-w-0 flex-1 font-mono" />}
                  />
                  <Autocomplete.Portal>
                    <Autocomplete.Positioner sideOffset={4} className="isolate z-50">
                      <Autocomplete.Popup className="max-h-(--available-height) w-(--anchor-width) min-w-56 overflow-y-auto rounded-lg bg-popover p-1 text-popover-foreground shadow-lg ring-1 ring-border">
                        <Autocomplete.Empty className="px-2 py-1.5 text-xs text-muted-foreground empty:hidden">
                          {t("agents:t3Policy.preview.instanceNoMatch")}
                        </Autocomplete.Empty>
                        <Autocomplete.List>
                          {(id: string) => {
                            const match = instanceSuggestions.find((x) => x.id === id);
                            return (
                              <Autocomplete.Item
                                key={id}
                                value={id}
                                className="flex min-h-8 cursor-default items-center rounded-md px-2 py-1.5 font-mono text-xs outline-hidden select-none data-highlighted:bg-accent data-highlighted:text-accent-foreground"
                              >
                                {match?.label ?? id}
                              </Autocomplete.Item>
                            );
                          }}
                        </Autocomplete.List>
                      </Autocomplete.Popup>
                    </Autocomplete.Positioner>
                  </Autocomplete.Portal>
                </Autocomplete.Root>
              ) : (
                <Input
                  id="t3-policy-preview-instance"
                  className="min-w-0 flex-1 font-mono"
                  placeholder={t("agents:t3Policy.preview.instancePlaceholder")}
                  value={instanceId}
                  onChange={(e) => setInstanceId(e.target.value)}
                />
              )}
              <Button
                type="submit"
                size="sm"
                disabled={
                  (request.instanceId === instanceId.trim() && previewQuery.isFetching) ||
                  (includeDraft && !draftValid)
                }
              >
                {previewQuery.isFetching ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <RefreshCwIcon data-icon="inline-start" />
                )}
                {t("agents:t3Policy.preview.run")}
              </Button>
              {instanceId.trim() !== "" ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  onClick={() => {
                    setInstanceId("");
                    runPreview("", includeDraft);
                  }}
                >
                  {t("agents:t3Policy.preview.clearInstance")}
                </Button>
              ) : null}
            </div>
            <FieldDescription>{t("agents:t3Policy.preview.instanceHelp")}</FieldDescription>
          </Field>
        ) : null}

        {hasUnsavedChanges ? (
          <Field orientation="horizontal" className="w-auto gap-2">
            <Switch
              id="t3-policy-preview-draft"
              checked={includeDraft}
              disabled={!draftValid}
              onCheckedChange={(checked) => {
                setIncludeDraft(checked);
                runPreview(instanceId, checked);
              }}
            />
            <FieldLabel htmlFor="t3-policy-preview-draft" className="font-normal">
              {t("agents:t3Policy.preview.includeDraft")}
            </FieldLabel>
          </Field>
        ) : null}
      </form>

      {canViewInstances && instancesRes.isError ? (
        <ErrorAlert
          error={instancesRes.error}
          onRetry={
            isApiError(instancesRes.error, "PERMISSION_DENIED")
              ? undefined
              : () => void instancesRes.refetch()
          }
        />
      ) : null}
      {previewQuery.isError &&
      request.instanceId === instanceId.trim() &&
      request.includeDraft === includeDraft ? (
        <ErrorAlert
          error={previewQuery.error}
          onRetry={
            isApiError(previewQuery.error, "PERMISSION_DENIED")
              ? undefined
              : () => void previewQuery.refetch()
          }
        />
      ) : null}

      {previewQuery.isFetching ? (
        <Skeleton className="h-64" />
      ) : result ? (
        <div
          role="status"
          className="flex min-w-0 flex-col gap-4"
          data-testid="t3-policy-preview-result"
        >
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant="outline">
              {result.scope === "instance"
                ? t("agents:t3Policy.preview.scopeInstance", {
                    id: result.instance_id || request.instanceId,
                  })
                : t("agents:t3Policy.preview.scopeTemplate")}
            </Badge>
            {result.restart_required ? (
              <Badge
                data-testid="t3-policy-restart-badge"
                variant="ghost"
                className="bg-warning/10 text-warning-foreground"
              >
                <TriangleAlertIcon data-icon="inline-start" />
                {t("agents:t3Policy.preview.restartRequired")}
              </Badge>
            ) : result.scope === "instance" && !result.applied_digest ? (
              <Badge data-testid="t3-policy-restart-badge" variant="outline">
                {t("agents:t3Policy.preview.restartUnknown")}
              </Badge>
            ) : (
              <Badge
                data-testid="t3-policy-restart-badge"
                variant="ghost"
                className="bg-success/10 text-success-foreground"
              >
                <CircleCheckIcon data-icon="inline-start" />
                {t("agents:t3Policy.preview.noRestartRequired")}
              </Badge>
            )}
          </div>
          {result.scope === "instance" ? (
            <>
              {request.includeDraft ? (
                <p className="text-xs">{t("agents:t3Policy.preview.current")}</p>
              ) : null}
              <PolicyApplication
                receipt={result.policy_application}
                desired={result.desired_mcp_limitations}
              />
            </>
          ) : (
            <McpLimitations desired={result.desired_mcp_limitations} />
          )}

          <div className="grid gap-2 rounded-lg bg-muted/30 p-3.5 text-xs">
            <div className="flex flex-col gap-0.5">
              <span className="text-muted-foreground">
                {t("agents:t3Policy.preview.effectiveDigest")}
              </span>
              <span
                data-testid="t3-policy-effective-digest"
                className="break-all font-mono text-foreground"
              >
                {result.effective_digest}
              </span>
            </div>
            {result.scope === "instance" ? (
              <>
                <div className="flex flex-col gap-0.5 border-t pt-2">
                  <span className="text-muted-foreground">
                    {t("agents:t3Policy.preview.desiredDigest")}
                  </span>
                  <span
                    data-testid="t3-policy-desired-digest"
                    className="break-all font-mono text-foreground"
                  >
                    {result.desired_digest || "—"}
                  </span>
                </div>
                <div className="flex flex-col gap-0.5 border-t pt-2">
                  <span className="text-muted-foreground">
                    {t("agents:t3Policy.preview.appliedDigest")}
                  </span>
                  <span
                    data-testid="t3-policy-applied-digest"
                    className="break-all font-mono text-foreground"
                  >
                    {result.applied_digest || "—"}
                  </span>
                </div>
              </>
            ) : null}
          </div>

          <div className="flex flex-col gap-2">
            <span className="text-xs font-medium text-muted-foreground">
              {t("agents:t3Policy.preview.lockedSettings")}
            </span>
            {result.locked_settings.length > 0 ? (
              <div data-testid="t3-policy-locked-settings" className="flex flex-wrap gap-1.5">
                {result.locked_settings.map((key) => (
                  <Badge key={key} variant="outline" className="font-mono text-xs">
                    <LockIcon data-icon="inline-start" />
                    {key}
                  </Badge>
                ))}
              </div>
            ) : (
              <span className="text-xs text-muted-foreground">
                {t("agents:t3Policy.preview.noLockedSettings")}
              </span>
            )}
          </div>

          <div className="flex flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-xs font-medium text-muted-foreground">
                {t("agents:t3Policy.preview.policyJsonLabel")}
              </span>
              <div className="flex items-center gap-2">
                {jsonPreview.truncated ? (
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    onClick={() => setFullJsonKey(showFullJson ? null : resultKey)}
                  >
                    {showFullJson
                      ? t("agents:t3Policy.preview.showPreviewJson")
                      : t("agents:t3Policy.preview.showFullJson")}
                  </Button>
                ) : null}
                <Button type="button" variant="outline" size="sm" onClick={() => void copyJson()}>
                  <CopyIcon data-icon="inline-start" />
                  {t("agents:t3Policy.preview.copy")}
                </Button>
              </div>
            </div>
            <pre
              data-testid="t3-policy-preview-json"
              className="max-h-96 overflow-auto rounded-lg bg-muted/40 p-3 font-mono text-xs text-foreground"
            >
              {showFullJson ? formattedJson : jsonPreview.text}
            </pre>
          </div>
        </div>
      ) : null}
    </>
  );
}
