import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { InfoIcon, ShieldAlertIcon } from "~/components/icons";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { ToggleGroup, ToggleGroupItem } from "~/components/ui/toggle-group";
import { capKeys, mcpQuery } from "~/features/capabilities/api";
import { AgentPicker, type AgentKind } from "~/features/capabilities/components/AgentPicker";
import { McpNameWarning } from "~/features/capabilities/components/McpNameWarning";
import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { filterMcpSecrets, gatewayMcpSecretIds } from "~/features/capabilities/secretFilter";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";

export type MarketplaceItem = components["schemas"]["CapabilityMarketplaceItem"];
export type MarketplaceParam = components["schemas"]["CapabilityMarketplaceParam"];
export type CustomMcpPrefill = components["schemas"]["CapabilityMarketplaceCustomMcp"];
type BindingInput = components["schemas"]["CapabilityMarketplaceBindingInput"];
export type InstallMarketplaceResult = Awaited<
  ReturnType<typeof api.capabilities.installMarketplaceItem>
>;

const NO_SECRET = "__none__";

export function MarketplaceInstallDialog({
  tenant,
  projectId,
  item,
  onClose,
  onInstalled,
}: {
  tenant: string;
  projectId?: string;
  item: MarketplaceItem;
  onClose: () => void;
  onInstalled?: (res: InstallMarketplaceResult) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const id = useId();
  const secrets = useQuery(
    secretsQuery(tenant, projectId ? { project_id: projectId } : { scope: "tenant" }),
  );
  const existingMcps = useQuery({
    ...mcpQuery(tenant, projectId),
    enabled: item.kind === "mcp",
    retry: false,
  });

  const [name, setName] = useState(item.suggested_name);
  const [mode, setMode] = useState<"default" | "optional">(
    item.kind === "plugin" ? "optional" : "default",
  );
  const [agents, setAgents] = useState<AgentKind[]>([]);
  const [mcpTransport, setMcpTransport] = useState<"remote" | "stdio">(
    item.mcp_remote ? "remote" : "stdio",
  );
  const [deliveryMode, setDeliveryMode] = useState<"direct" | "gateway">("gateway");
  const gwSecretIds = gatewayMcpSecretIds(existingMcps.data?.items);
  const selectableSecrets = filterMcpSecrets(secrets.data?.items, {
    scope: projectId && item.kind !== "plugin" ? "project" : "tenant",
    projectId: item.kind !== "plugin" ? projectId : undefined,
    excludeIds:
      item.kind === "mcp" && (mcpTransport === "stdio" || deliveryMode === "direct")
        ? gwSecretIds
        : undefined,
  });
  const [secretChoices, setSecretChoices] = useState<Record<string, string>>({});
  const [literalValues, setLiteralValues] = useState<Record<string, string>>(() => {
    const init: Record<string, string> = {};
    for (const p of [...(item.mcp_remote?.headers ?? []), ...(item.mcp_stdio?.env ?? [])]) {
      if (!p.secret && p.default_value) init[p.name] = p.default_value;
    }
    return init;
  });

  const activeParams: MarketplaceParam[] =
    item.kind === "mcp"
      ? mcpTransport === "remote"
        ? (item.mcp_remote?.headers ?? [])
        : (item.mcp_stdio?.env ?? [])
      : [];

  const paramsValid = activeParams.every((p) => {
    if (!p.required) return true;
    if (p.secret) return Boolean(secretChoices[p.name]);
    return Boolean((literalValues[p.name] ?? "").trim());
  });

  const valid = CAPABILITY_NAME_RE.test(name.trim()) && paramsValid;

  const install = useApiMutation({
    mutationFn: () => {
      const bindings: BindingInput[] = [];
      for (const p of activeParams) {
        if (p.secret) {
          const sid = secretChoices[p.name];
          if (sid) bindings.push({ name: p.name, secret_id: sid });
        } else {
          const val = (literalValues[p.name] ?? "").trim();
          if (val) bindings.push({ name: p.name, value: val });
        }
      }
      return api.capabilities.installMarketplaceItem({
        body: {
          id: item.id,
          scope: projectId && item.kind !== "plugin" ? "project" : "tenant",
          ...(projectId && item.kind !== "plugin" ? { project_id: projectId } : {}),
          name: name.trim(),
          mode,
          ...(item.kind !== "plugin" && agents.length > 0 ? { applicable_agents: agents } : {}),
          ...(item.kind === "mcp" ? { mcp_transport: mcpTransport } : {}),
          ...(item.kind === "mcp" && mcpTransport === "remote"
            ? { delivery_mode: deliveryMode }
            : {}),
          ...(bindings.length > 0 ? { bindings } : {}),
        },
        headers: { "X-OpenGent-Tenant": tenant },
      });
    },
    invalidate: [
      capKeys.kind(tenant, item.kind),
      capKeys.assignmentLists(tenant),
      [...capKeys.all(tenant), "marketplace"],
    ],
    success: (res) =>
      res.status === "pending_review"
        ? t("capabilities:marketplace.dialog.pluginPendingToast", { name: res.name })
        : t("capabilities:marketplace.dialog.installedToast", { name: res.name }),
    onSuccess: (res) => {
      onClose();
      onInstalled?.(res);
    },
    toastError: false,
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !install.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t("capabilities:marketplace.dialog.title", { name: item.title })}
          </DialogTitle>
        </DialogHeader>
        <div className="max-h-[68vh] overflow-y-auto pr-1">
          <FieldGroup>
            {install.isError ? <ErrorAlert error={install.error} /> : null}

            {item.kind === "plugin" ? (
              <Alert>
                <ShieldAlertIcon />
                <AlertDescription>
                  {t("capabilities:marketplace.dialog.pluginReviewNotice")}
                </AlertDescription>
              </Alert>
            ) : null}

            {item.kind === "skill" ? (
              <Alert>
                <InfoIcon />
                <AlertDescription>
                  {t("capabilities:marketplace.dialog.skillGitNotice")}
                </AlertDescription>
              </Alert>
            ) : null}

            <Field>
              <FieldLabel htmlFor={`${id}-name`}>
                {t("capabilities:marketplace.dialog.nameLabel")}
              </FieldLabel>
              <Input
                id={`${id}-name`}
                className="font-mono"
                value={name}
                disabled={install.isPending}
                onChange={(e) => setName(e.target.value)}
              />
              <FieldDescription>{t("capabilities:marketplace.dialog.nameHelp")}</FieldDescription>
              {item.kind === "mcp" && <McpNameWarning name={name} />}
            </Field>

            {item.kind !== "plugin" ? (
              <AgentPicker
                tenant={tenant}
                capability={item.kind}
                idPrefix={`${id}-agent`}
                value={agents}
                onChange={setAgents}
              />
            ) : null}

            <Field>
              <FieldLabel>{t("capabilities:fields.mode")}</FieldLabel>
              <OptionSelect
                label={t("capabilities:fields.mode")}
                value={mode}
                disabled={install.isPending}
                options={[
                  { value: "default", label: t("capabilities:modes.default") },
                  { value: "optional", label: t("capabilities:modes.optional") },
                ]}
                onChange={(v) => setMode(v as "default" | "optional")}
              />
            </Field>

            {item.kind === "mcp" && item.mcp_remote && item.mcp_stdio ? (
              <Field>
                <FieldLabel>{t("capabilities:marketplace.dialog.transportLabel")}</FieldLabel>
                <ToggleGroup
                  value={[mcpTransport]}
                  onValueChange={(vals) => {
                    const next = vals[0] as "remote" | "stdio" | undefined;
                    if (next) setMcpTransport(next);
                  }}
                  variant="outline"
                  size="sm"
                  spacing={1}
                >
                  <ToggleGroupItem value="remote">
                    {t("capabilities:marketplace.transportRemote")}
                  </ToggleGroupItem>
                  <ToggleGroupItem value="stdio">
                    {t("capabilities:marketplace.transportStdio")}
                  </ToggleGroupItem>
                </ToggleGroup>
              </Field>
            ) : null}

            {item.kind === "mcp" && mcpTransport === "remote" ? (
              <Field>
                <FieldLabel>{t("capabilities:marketplace.dialog.deliveryModeLabel")}</FieldLabel>
                <OptionSelect
                  label={t("capabilities:marketplace.dialog.deliveryModeLabel")}
                  value={deliveryMode}
                  disabled={install.isPending}
                  options={[
                    {
                      value: "gateway",
                      label: t("capabilities:marketplace.dialog.deliveryGateway"),
                    },
                    {
                      value: "direct",
                      label: t("capabilities:marketplace.dialog.deliveryDirect"),
                    },
                  ]}
                  onChange={(v) => setDeliveryMode(v as "direct" | "gateway")}
                />
              </Field>
            ) : null}

            {activeParams.length > 0 ? (
              <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3">
                <p className="text-xs font-medium">
                  {t("capabilities:marketplace.dialog.paramsLabel")}
                </p>
                {activeParams.map((p) => (
                  <Field key={p.name}>
                    <FieldLabel className="flex items-center gap-1.5 font-mono text-xs">
                      <span>{p.name}</span>
                      {p.required ? (
                        <Badge variant="destructive" className="h-4 px-1 text-xs">
                          {t("capabilities:marketplace.dialog.requiredTag")}
                        </Badge>
                      ) : null}
                      {p.secret ? (
                        <Badge variant="secondary" className="h-4 px-1 text-xs">
                          {t("capabilities:marketplace.dialog.secretTag")}
                        </Badge>
                      ) : null}
                    </FieldLabel>
                    {p.secret ? (
                      <>
                        <OptionSelect
                          label={p.name}
                          value={secretChoices[p.name] ?? NO_SECRET}
                          disabled={install.isPending}
                          options={[
                            {
                              value: NO_SECRET,
                              label: p.required
                                ? t("capabilities:marketplace.dialog.pickSecret")
                                : t("capabilities:marketplace.dialog.pickSecretOptional"),
                            },
                            ...selectableSecrets.map((s) => ({
                              value: s.id,
                              label: s.name,
                            })),
                          ]}
                          onChange={(v) =>
                            setSecretChoices((prev) => ({
                              ...prev,
                              [p.name]: v === NO_SECRET ? "" : v,
                            }))
                          }
                        />
                        {selectableSecrets.length === 0 ? (
                          <FieldDescription>
                            {t("capabilities:marketplace.dialog.noSecretsHint")}
                          </FieldDescription>
                        ) : null}
                      </>
                    ) : (
                      <Input
                        className="font-mono text-xs"
                        value={literalValues[p.name] ?? ""}
                        disabled={install.isPending}
                        onChange={(e) =>
                          setLiteralValues((prev) => ({ ...prev, [p.name]: e.target.value }))
                        }
                      />
                    )}
                    {p.description ? <FieldDescription>{p.description}</FieldDescription> : null}
                  </Field>
                ))}
              </div>
            ) : null}
          </FieldGroup>
        </div>
        <DialogFooter>
          <Button type="button" variant="outline" disabled={install.isPending} onClick={onClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            type="button"
            disabled={!valid || install.isPending}
            onClick={() => install.mutate()}
          >
            {install.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("capabilities:marketplace.dialog.submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
