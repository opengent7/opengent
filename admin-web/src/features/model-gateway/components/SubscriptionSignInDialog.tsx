import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLinkIcon, KeyRoundIcon, ShieldAlertIcon } from "~/components/icons";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { backoffPollInterval } from "~/api/polling";
import { CopyButton } from "~/components/CopyButton";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Checkbox } from "~/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { toast } from "~/components/ui/toast";
import {
  type GatewayDeviceSignin,
  type GatewayProvider,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { useCountdownTick } from "~/hooks/useSecondTick";
import { safeHttpsUrl } from "~/lib/safeUrl";

const GHE_HOST_RE = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.ghe\.com$/i;

function formatRemaining(expiresAt: string, nowMs: number): string {
  const diffSec = Math.max(0, Math.floor((Date.parse(expiresAt) - nowMs) / 1000));
  const min = Math.floor(diffSec / 60);
  const sec = diffSec % 60;
  return `${min}:${String(sec).padStart(2, "0")}`;
}

function DeviceSigninCountdown({ expiresAt }: { expiresAt: string }) {
  const { t } = useTranslation("modelGateway");
  const expiresMs = Date.parse(expiresAt);
  const targetMs = Number.isNaN(expiresMs) ? null : expiresMs;
  const nowMs = useCountdownTick(targetMs);
  return (
    <span>
      {t("accounts.signInDialog.waitingStatus", {
        remaining: formatRemaining(expiresAt, nowMs),
      })}
    </span>
  );
}

type SubscriptionSignInDialogProps = {
  tenant: string;
  provider: GatewayProvider;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  initialLabel?: string;
  onCompleted?: () => void;
};

export function SubscriptionSignInDialog({
  tenant,
  provider,
  open,
  onOpenChange,
  initialLabel = "",
  onCompleted,
}: SubscriptionSignInDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      {open ? (
        <SubscriptionSignInBody
          key={`${provider.id}:${initialLabel}`}
          tenant={tenant}
          provider={provider}
          initialLabel={initialLabel}
          onClose={() => onOpenChange(false)}
          onCompleted={onCompleted}
        />
      ) : null}
    </Dialog>
  );
}

function SubscriptionSignInBody({
  tenant,
  provider,
  initialLabel,
  onClose,
  onCompleted,
}: {
  tenant: string;
  provider: GatewayProvider;
  initialLabel: string;
  onClose: () => void;
  onCompleted?: () => void;
}) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();
  const isChatGPT = provider.upstream_provider === "chatgpt";
  const isCopilot = provider.upstream_provider === "copilot";

  const [tosAccepted, setTosAccepted] = useState(false);
  const [accountLabel, setAccountLabel] = useState(initialLabel);
  const [enterpriseHost, setEnterpriseHost] = useState("");
  const [flowKind, setFlowKind] = useState<"device_code" | "oauth_pkce">(
    isChatGPT ? "oauth_pkce" : "device_code",
  );
  const [fallbackNotice, setFallbackNotice] = useState(false);
  const [signin, setSignin] = useState<GatewayDeviceSignin | null>(null);
  const [callbackUrl, setCallbackUrl] = useState("");
  const [error, setError] = useState<unknown>(null);
  const completedRef = useRef(false);

  const trimmedHost = enterpriseHost.trim();
  const enterpriseHostValid = !isCopilot || trimmedHost === "" || GHE_HOST_RE.test(trimmedHost);

  const startMutation = useMutation({
    mutationFn: (requestedFlow: "device_code" | "oauth_pkce") =>
      api.modelGateway.startDeviceSignin({
        path: { provider: provider.id },
        headers: { "X-OpenGent-Tenant": tenant, "Idempotency-Key": crypto.randomUUID() },
        body: {
          flow_kind: requestedFlow,
          tos_accepted: true,
          ...(accountLabel.trim() ? { account_label: accountLabel.trim() } : {}),
          ...(isCopilot && trimmedHost ? { enterprise_host: trimmedHost } : {}),
        },
      }),
    onSuccess: (res) => {
      setError(null);
      completedRef.current = false;
      setSignin(res);
    },
    onError: (err, requestedFlow) => {
      if (
        isChatGPT &&
        requestedFlow === "device_code" &&
        isApiError(err, "DEVICE_SIGNIN_UNAVAILABLE")
      ) {
        setFlowKind("oauth_pkce");
        setFallbackNotice(true);
        setError(null);
        startMutation.mutate("oauth_pkce");
        return;
      }
      setError(err);
    },
  });

  const pollQuery = useQuery({
    queryKey: modelGatewayKeys.deviceSignin(tenant, signin?.id ?? ""),
    queryFn: ({ signal }) =>
      api.modelGateway.getDeviceSignin({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { signin: signin!.id },
        signal,
      }),
    enabled: signin !== null && signin.status === "waiting" && signin.flow_kind === "device_code",
    refetchInterval: (q) => {
      const cur = q.state.data ?? signin;
      if (!cur || cur.status !== "waiting") return false;
      return backoffPollInterval(Math.max(cur.poll_interval_seconds || 5, 2) * 1000, q);
    },
    retry: false,
  });

  const activeSignin = signin && signin.status !== "waiting" ? signin : (pollQuery.data ?? signin);
  const isCompleted = activeSignin?.status === "completed";

  useEffect(() => {
    if (!isCompleted || completedRef.current) return;
    completedRef.current = true;
    void queryClient.invalidateQueries({
      queryKey: modelGatewayKeys.accounts(tenant, provider.id),
    });
    void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.providers(tenant) });
    void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.routeGroups(tenant) });
    void queryClient.invalidateQueries({ queryKey: modelGatewayKeys.globalHealth(tenant) });
    toast.add({ type: "success", title: t("modelGateway:accounts.signInDialog.completedToast") });
    onCompleted?.();
    onClose();
  }, [isCompleted, onClose, onCompleted, provider.id, queryClient, t, tenant]);

  const completeCallbackMutation = useMutation({
    mutationFn: () =>
      api.modelGateway.completeDeviceSigninCallback({
        path: { signin: activeSignin!.id },
        headers: { "X-OpenGent-Tenant": tenant, "Idempotency-Key": crypto.randomUUID() },
        body: { callback_url: callbackUrl.trim() },
      }),
    onSuccess: async (res) => {
      setError(null);
      await queryClient.cancelQueries({
        queryKey: modelGatewayKeys.deviceSignin(tenant, res.id),
        exact: true,
      });
      queryClient.setQueryData(modelGatewayKeys.deviceSignin(tenant, res.id), res);
      setSignin(res);
    },
    onError: setError,
  });

  const cancelMutation = useMutation({
    mutationFn: () =>
      api.modelGateway.cancelDeviceSignin({
        path: { signin: activeSignin!.id },
        headers: { "X-OpenGent-Tenant": tenant, "Idempotency-Key": crypto.randomUUID() },
      }),
    onSuccess: async (res) => {
      await queryClient.cancelQueries({
        queryKey: modelGatewayKeys.deviceSignin(tenant, res.id),
        exact: true,
      });
      queryClient.setQueryData(modelGatewayKeys.deviceSignin(tenant, res.id), res);
      setSignin(res);
    },
    onError: setError,
  });

  const resetToSetup = (nextFlow?: "device_code" | "oauth_pkce") => {
    setSignin(null);
    setCallbackUrl("");
    setError(null);
    if (nextFlow) setFlowKind(nextFlow);
  };

  const verificationUrl = safeHttpsUrl(activeSignin?.verification_uri);
  const authorizeUrl = safeHttpsUrl(activeSignin?.authorize_url);

  return (
    <DialogContent className="sm:max-w-lg" data-testid="subscription-signin-dialog">
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">
          <KeyRoundIcon className="size-4" />
          {t("modelGateway:accounts.signInDialog.title", { name: provider.name })}
        </DialogTitle>
        <DialogDescription>{t("modelGateway:accounts.signInDialog.description")}</DialogDescription>
      </DialogHeader>

      <div className="flex flex-col gap-4 py-1">
        {error || pollQuery.error ? <ErrorAlert error={error ?? pollQuery.error} /> : null}
        {fallbackNotice ? (
          <Alert data-testid="device-fallback-notice">
            <AlertDescription className="text-xs">
              {t("modelGateway:accounts.signInDialog.deviceUnavailableFallback")}
            </AlertDescription>
          </Alert>
        ) : null}

        {!activeSignin ? (
          <FieldGroup>
            {isChatGPT ? (
              <Field>
                <FieldLabel>{t("modelGateway:accounts.signInDialog.flowLabel")}</FieldLabel>
                <ToggleGroup
                  value={[flowKind]}
                  onValueChange={(vals) => {
                    const next = vals[0] as "device_code" | "oauth_pkce" | undefined;
                    if (next) setFlowKind(next);
                  }}
                  variant="outline"
                  size="sm"
                  spacing={0}
                >
                  <ToggleGroupItem value="oauth_pkce">
                    {t("modelGateway:accounts.signInDialog.flowPkce")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="device_code">
                    {t("modelGateway:accounts.signInDialog.flowDeviceCode")}
                  </ToggleGroupItem>
                </ToggleGroup>
              </Field>
            ) : null}

            <Field>
              <FieldLabel htmlFor="sub-signin-label">
                {t("modelGateway:accounts.signInDialog.labelField")}
              </FieldLabel>
              <Input
                id="sub-signin-label"
                value={accountLabel}
                onChange={(e) => setAccountLabel(e.target.value)}
                placeholder={t("modelGateway:accounts.signInDialog.labelPlaceholder")}
              />
            </Field>

            {isCopilot ? (
              <Field data-invalid={!enterpriseHostValid}>
                <FieldLabel htmlFor="sub-signin-ghe-host">
                  {t("modelGateway:accounts.signInDialog.enterpriseHostField")}
                </FieldLabel>
                <Input
                  id="sub-signin-ghe-host"
                  value={enterpriseHost}
                  aria-invalid={!enterpriseHostValid}
                  onChange={(e) => setEnterpriseHost(e.target.value)}
                  placeholder={t("modelGateway:accounts.signInDialog.enterpriseHostPlaceholder")}
                />
                {!enterpriseHostValid ? (
                  <FieldError>
                    {t("modelGateway:accounts.signInDialog.enterpriseHostInvalid")}
                  </FieldError>
                ) : null}
              </Field>
            ) : null}

            <div className="rounded-lg border bg-muted/20 p-3">
              <div className="flex items-start gap-2.5">
                <Checkbox
                  id="sub-signin-tos"
                  checked={tosAccepted}
                  onCheckedChange={(v) => setTosAccepted(v === true)}
                />
                <label
                  htmlFor="sub-signin-tos"
                  className="cursor-pointer text-xs leading-relaxed text-foreground"
                >
                  {t("modelGateway:accounts.signInDialog.tosLabel")}
                </label>
              </div>
            </div>
          </FieldGroup>
        ) : activeSignin.status === "waiting" && activeSignin.flow_kind === "device_code" ? (
          <div className="flex flex-col gap-4" data-testid="device-code-waiting">
            <div className="flex flex-col items-center gap-3 rounded-lg border bg-muted/20 p-5 text-center">
              <div className="flex items-center gap-2">
                <span
                  className="font-mono text-xl font-medium tracking-widest text-foreground select-all"
                  data-testid="device-user-code"
                >
                  {activeSignin.user_code}
                </span>
                {activeSignin.user_code ? (
                  <CopyButton
                    value={activeSignin.user_code}
                    label={t("common:actions.copy")}
                    size="sm"
                  />
                ) : null}
              </div>
              {verificationUrl ? (
                <a
                  href={verificationUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground transition-colors hover:bg-primary/90"
                >
                  <span>{t("modelGateway:accounts.signInDialog.openVerification")}</span>
                  <ExternalLinkIcon className="size-3.5" />
                </a>
              ) : null}
              <p className="text-xs text-muted-foreground">
                {t("modelGateway:accounts.signInDialog.deviceStepHint", {
                  sec: Math.max(activeSignin.poll_interval_seconds || 5, 2),
                })}
              </p>
            </div>

            <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
              <span className="inline-flex items-center gap-2 tabular-nums">
                <Spinner className="size-3.5" />
                <DeviceSigninCountdown expiresAt={activeSignin.expires_at} />
              </span>
              {isChatGPT ? (
                <button
                  type="button"
                  className="text-xs text-primary underline-offset-4 hover:underline"
                  onClick={() => {
                    cancelMutation.mutate(undefined, {
                      onSettled: () => resetToSetup("oauth_pkce"),
                    });
                  }}
                >
                  {t("modelGateway:accounts.signInDialog.switchToPkce")}
                </button>
              ) : null}
            </div>
          </div>
        ) : activeSignin.status === "waiting" && activeSignin.flow_kind === "oauth_pkce" ? (
          <div className="flex flex-col gap-3.5" data-testid="pkce-callback-waiting">
            <div className="flex flex-col gap-2 rounded-lg border bg-muted/20 p-3.5 text-xs">
              <p className="text-foreground">{t("modelGateway:accounts.signInDialog.pkceStep1")}</p>
              {authorizeUrl ? (
                <div>
                  <a
                    href={authorizeUrl}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex h-8 items-center gap-1.5 rounded-md bg-primary px-3 text-xs font-medium text-primary-foreground transition-colors hover:bg-primary/90"
                  >
                    <span>{t("modelGateway:accounts.signInDialog.pkceOpenAuthorize")}</span>
                    <ExternalLinkIcon className="size-3.5" />
                  </a>
                </div>
              ) : null}
              <p className="pt-1 text-muted-foreground">
                {t("modelGateway:accounts.signInDialog.pkceStep2")}
              </p>
            </div>

            <Field>
              <FieldLabel htmlFor="sub-signin-callback-url">
                {t("modelGateway:accounts.signInDialog.pkceCallbackLabel")}
              </FieldLabel>
              <Input
                id="sub-signin-callback-url"
                className="font-mono text-xs"
                value={callbackUrl}
                onChange={(e) => setCallbackUrl(e.target.value)}
                placeholder={t("modelGateway:accounts.signInDialog.pkceCallbackPlaceholder")}
              />
            </Field>
          </div>
        ) : (
          <Alert variant="destructive" data-testid="signin-terminal-alert">
            <ShieldAlertIcon className="size-4" />
            <AlertDescription className="text-xs">
              {activeSignin.status === "expired"
                ? t("modelGateway:accounts.signInDialog.expiredStatus")
                : activeSignin.status === "cancelled"
                  ? t("modelGateway:accounts.signInDialog.cancelledStatus")
                  : t("modelGateway:accounts.signInDialog.failedStatus", {
                      code: activeSignin.error_code || "FAILED",
                    })}
            </AlertDescription>
          </Alert>
        )}
      </div>

      <DialogFooter>
        {!activeSignin ? (
          <>
            <Button type="button" variant="outline" onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button
              type="button"
              disabled={!tosAccepted || !enterpriseHostValid || startMutation.isPending}
              onClick={() => startMutation.mutate(flowKind)}
            >
              {startMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("modelGateway:accounts.signInDialog.startButton")}
            </Button>
          </>
        ) : activeSignin.status === "waiting" && activeSignin.flow_kind === "device_code" ? (
          <>
            <Button
              type="button"
              variant="outline"
              disabled={cancelMutation.isPending}
              onClick={() => cancelMutation.mutate()}
            >
              {cancelMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("modelGateway:accounts.signInDialog.cancelSession")}
            </Button>
          </>
        ) : activeSignin.status === "waiting" && activeSignin.flow_kind === "oauth_pkce" ? (
          <>
            <Button
              type="button"
              variant="outline"
              disabled={cancelMutation.isPending || completeCallbackMutation.isPending}
              onClick={() => cancelMutation.mutate()}
            >
              {t("modelGateway:accounts.signInDialog.cancelSession")}
            </Button>
            <Button
              type="button"
              disabled={!callbackUrl.trim() || completeCallbackMutation.isPending}
              onClick={() => completeCallbackMutation.mutate()}
            >
              {completeCallbackMutation.isPending ? <Spinner data-icon="inline-start" /> : null}
              {t("modelGateway:accounts.signInDialog.pkceSubmit")}
            </Button>
          </>
        ) : (
          <>
            <Button type="button" variant="outline" onClick={onClose}>
              {t("common:actions.cancel")}
            </Button>
            <Button type="button" onClick={() => resetToSetup()}>
              {t("modelGateway:accounts.signInDialog.retry")}
            </Button>
          </>
        )}
      </DialogFooter>
    </DialogContent>
  );
}
