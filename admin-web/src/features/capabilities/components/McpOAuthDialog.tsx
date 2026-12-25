import type { components } from "@opengent/sdk";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLinkIcon, KeyRoundIcon, ShieldCheckIcon, Trash2Icon } from "~/components/icons";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { errorMessage } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { capKeys, mcpOAuthStatusQuery } from "~/features/capabilities/api";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";
import { safeHttpsUrl } from "~/lib/safeUrl";

type Mcp = components["schemas"]["McpServer"];

type McpOAuthDialogProps = {
  tenant: string;
  mcp: Mcp;
  onClose: () => void;
};

export function McpOAuthDialog({ tenant, mcp, onClose }: McpOAuthDialogProps) {
  const { t } = useTranslation(["capabilities", "common"]);
  const qc = useQueryClient();
  const { formatDateTime } = useTimeZoneFormats();
  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const revokeTriggerRef = useRef<HTMLButtonElement>(null);
  const statusQuery = useQuery(mcpOAuthStatusQuery(tenant, mcp.id));

  const authorize = useMutation({
    mutationFn: () =>
      api.mcpServers.authorizeOAuth({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { mcp_server: mcp.id },
      }),
    onSuccess: (res) => {
      const safeUrl = safeHttpsUrl(res.authorization_url);
      if (!safeUrl) {
        toast.add({ type: "error", title: t("common:errors.unexpected") });
        return;
      }
      window.location.assign(safeUrl);
    },
    onError: (err) => {
      toast.add({ type: "error", title: errorMessage(err) });
    },
  });

  const revoke = useMutation({
    mutationFn: () =>
      api.mcpServers.revokeOAuthToken({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { mcp_server: mcp.id },
      }),
    onSuccess: () => {
      toast.add({ type: "success", title: t("capabilities:mcp.oauth.revoked") });
      void qc.invalidateQueries({ queryKey: capKeys.mcpOAuth(tenant, mcp.id) });
    },
    onError: (err) => {
      toast.add({ type: "error", title: errorMessage(err) });
    },
  });

  const status = statusQuery.data;
  const busy = authorize.isPending || revoke.isPending;
  const actionError = authorize.error ?? revoke.error;

  const cancelRevoke = () => {
    setConfirmRevoke(false);
    queueMicrotask(() => revokeTriggerRef.current?.focus());
  };

  return (
    <Dialog
      open
      onOpenChange={(o) => {
        if (o || busy) return;
        if (confirmRevoke) {
          cancelRevoke();
          return;
        }
        onClose();
      }}
    >
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{t("capabilities:mcp.oauth.title", { name: mcp.name })}</DialogTitle>
          <DialogDescription>{t("capabilities:mcp.oauth.description")}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-3 py-1">
          {actionError ? <ErrorAlert error={actionError} /> : null}
          {statusQuery.isPending ? (
            <div className="flex items-center justify-center py-6">
              <Spinner />
            </div>
          ) : statusQuery.error ? (
            <ErrorAlert error={statusQuery.error} onRetry={() => void statusQuery.refetch()} />
          ) : status ? (
            <div className="flex flex-col gap-2.5 rounded-lg bg-muted/30 p-3.5 text-sm">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-xs">
                  {status.connected ? (
                    <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                      <ShieldCheckIcon className="size-3.5 text-success-foreground" />
                      {t("capabilities:mcp.oauth.statusConnected")}
                    </span>
                  ) : (
                    <Badge variant="outline" className="gap-1">
                      <KeyRoundIcon className="size-3.5" />
                      {t("capabilities:mcp.oauth.statusDisconnected")}
                    </Badge>
                  )}
                  <span className="text-muted-foreground">
                    {t(`capabilities:mcp.oauth.tokenScopes.${status.token_scope}`)}
                  </span>
                </div>
                {status.connected && status.has_refresh_token ? (
                  <span className="text-xs text-muted-foreground">
                    {t("capabilities:mcp.oauth.refreshAvailable")}
                  </span>
                ) : null}
              </div>
              {status.connected && status.expires_at ? (
                <div className="flex items-center justify-between text-xs text-muted-foreground">
                  <span>{t("capabilities:mcp.oauth.expiresAt")}</span>
                  <span className="font-mono">{formatDateTime(status.expires_at)}</span>
                </div>
              ) : null}
              {status.connected && status.scope ? (
                <div className="flex items-center justify-between gap-3 text-xs text-muted-foreground">
                  <span>{t("capabilities:mcp.oauth.grantedScopes")}</span>
                  <span className="truncate font-mono">{status.scope}</span>
                </div>
              ) : null}
            </div>
          ) : null}
          {confirmRevoke ? (
            <div
              role="region"
              aria-labelledby="mcp-oauth-revoke-title"
              aria-describedby="mcp-oauth-revoke-desc"
              className="flex flex-col gap-2 rounded-lg bg-destructive/10 p-3.5 text-xs"
            >
              <div id="mcp-oauth-revoke-title" className="font-medium text-destructive-foreground">
                {t("capabilities:mcp.oauth.revokeTitle")}
              </div>
              <p id="mcp-oauth-revoke-desc" className="text-muted-foreground">
                {t("capabilities:mcp.oauth.revokeDescription", { name: mcp.name })}
              </p>
            </div>
          ) : null}
        </div>
        <DialogFooter className="flex-wrap justify-between gap-2 sm:justify-between">
          {confirmRevoke ? (
            <div className="flex w-full items-center justify-end gap-2">
              <Button
                type="button"
                variant="outline"
                autoFocus
                disabled={busy}
                onClick={cancelRevoke}
              >
                {t("common:actions.cancel")}
              </Button>
              <Button
                type="button"
                variant="destructive"
                disabled={busy}
                onClick={async () => {
                  authorize.reset();
                  try {
                    await revoke.mutateAsync();
                    setConfirmRevoke(false);
                  } catch {}
                }}
              >
                {revoke.isPending ? (
                  <Spinner data-icon="inline-start" />
                ) : (
                  <Trash2Icon data-icon="inline-start" />
                )}
                {t("capabilities:mcp.oauth.revoke")}
              </Button>
            </div>
          ) : (
            <>
              <div>
                {status?.connected ? (
                  <Button
                    ref={revokeTriggerRef}
                    type="button"
                    variant="destructive"
                    size="sm"
                    disabled={busy}
                    onClick={() => setConfirmRevoke(true)}
                  >
                    <Trash2Icon data-icon="inline-start" />
                    {t("capabilities:mcp.oauth.revoke")}
                  </Button>
                ) : null}
              </div>
              <div className="flex items-center gap-2">
                <Button type="button" variant="outline" disabled={busy} onClick={onClose}>
                  {t("common:actions.close")}
                </Button>
                <Button
                  type="button"
                  disabled={busy}
                  onClick={() => {
                    revoke.reset();
                    authorize.mutate();
                  }}
                >
                  {authorize.isPending ? (
                    <Spinner data-icon="inline-start" />
                  ) : (
                    <ExternalLinkIcon data-icon="inline-start" />
                  )}
                  {status?.connected
                    ? t("capabilities:mcp.oauth.reauthorize")
                    : t("capabilities:mcp.oauth.authorize")}
                </Button>
              </div>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
