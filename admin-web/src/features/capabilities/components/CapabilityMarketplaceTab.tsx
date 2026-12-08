import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import {
  BlocksIcon,
  CheckIcon,
  DownloadIcon,
  ExternalLinkIcon,
  InfoIcon,
  PlugIcon,
  SearchIcon,
  ServerCogIcon,
  ShieldAlertIcon,
} from "lucide-react";
import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "~/components/ui/card";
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
import { capKeys, type CapabilityKind, marketplaceQuery } from "~/features/capabilities/api";
import { CAPABILITY_NAME_RE } from "~/features/capabilities/limits";
import { secretsQuery } from "~/features/config/api";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { useApiMutation } from "~/hooks/useApiMutation";

type MarketplaceItem = components["schemas"]["CapabilityMarketplaceItem"];
type MarketplaceParam = components["schemas"]["CapabilityMarketplaceParam"];
type BindingInput = components["schemas"]["CapabilityMarketplaceBindingInput"];
type InstallResult = Awaited<ReturnType<typeof api.capabilities.installMarketplaceItem>>;

const ALL_CATEGORIES = "__all__";
const NO_SECRET = "__none__";

const KIND_TO_TAB: Record<CapabilityKind, "skills" | "mcp" | "plugins"> = {
  skill: "skills",
  mcp: "mcp",
  plugin: "plugins",
};

export function CapabilityMarketplaceTab({
  tenant,
  onOpenTab,
}: {
  tenant: string;
  onOpenTab?: (tab: "skills" | "mcp" | "plugins") => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const [kind, setKind] = useState<CapabilityKind>("mcp");
  const [category, setCategory] = useState("");
  const [q, setQ] = useState("");
  const [cursorStack, setCursorStack] = useState<string[]>([]);
  const [installing, setInstalling] = useState<MarketplaceItem | null>(null);

  const pageToken = cursorStack[cursorStack.length - 1];
  const query = useQuery(marketplaceQuery(tenant, { kind, category, q: q.trim(), pageToken }));

  const counts = query.data?.counts ?? { mcp: 0, skill: 0, plugin: 0 };
  const categories = query.data?.categories ?? [];
  const items = query.data?.items ?? [];

  const resetPaging = () => setCursorStack([]);

  return (
    <div className="flex flex-col gap-5">
      <p className="text-sm text-muted-foreground">{t("capabilities:marketplace.description")}</p>

      <div className="flex flex-wrap items-center justify-between gap-3">
        <ToggleGroup
          value={[kind]}
          onValueChange={(vals) => {
            const next = vals[0] as CapabilityKind | undefined;
            if (next && next !== kind) {
              setKind(next);
              setCategory("");
              resetPaging();
            }
          }}
          variant="outline"
          size="sm"
          spacing={1}
        >
          <ToggleGroupItem value="mcp">
            <ServerCogIcon className="mr-1.5 size-3.5" />
            {t("capabilities:marketplace.kindCounts.mcp", { count: counts.mcp })}
          </ToggleGroupItem>
          <ToggleGroupItem value="skill">
            <BlocksIcon className="mr-1.5 size-3.5" />
            {t("capabilities:marketplace.kindCounts.skill", { count: counts.skill })}
          </ToggleGroupItem>
          <ToggleGroupItem value="plugin">
            <PlugIcon className="mr-1.5 size-3.5" />
            {t("capabilities:marketplace.kindCounts.plugin", { count: counts.plugin })}
          </ToggleGroupItem>
        </ToggleGroup>

        <div className="flex flex-wrap items-center gap-2">
          <div className="relative w-64">
            <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              aria-label={t("capabilities:marketplace.searchPlaceholder")}
              className="pl-8"
              placeholder={t("capabilities:marketplace.searchPlaceholder")}
              value={q}
              onChange={(e) => {
                setQ(e.target.value);
                resetPaging();
              }}
            />
          </div>
          {categories.length > 0 ? (
            <OptionSelect
              className="w-40"
              label={t("capabilities:marketplace.allCategories")}
              value={category || ALL_CATEGORIES}
              options={[
                { value: ALL_CATEGORIES, label: t("capabilities:marketplace.allCategories") },
                ...categories.map((c) => ({ value: c, label: c })),
              ]}
              onChange={(v) => {
                setCategory(v === ALL_CATEGORIES ? "" : v);
                resetPaging();
              }}
            />
          ) : null}
          {query.data ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {t("capabilities:marketplace.totalCount", { total: query.data.total })}
            </span>
          ) : null}
        </div>
      </div>

      {query.isError ? (
        <ErrorAlert error={query.error} />
      ) : query.isPending ? (
        <div className="flex justify-center py-12">
          <Spinner />
        </div>
      ) : items.length === 0 ? (
        <Card>
          <CardContent className="flex flex-col items-center gap-1 py-10 text-center">
            <p className="text-sm font-medium">{t("capabilities:marketplace.emptyTitle")}</p>
            <p className="text-xs text-muted-foreground">
              {t("capabilities:marketplace.emptyDescription")}
            </p>
          </CardContent>
        </Card>
      ) : (
        <>
          <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
            {items.map((item) => (
              <Card key={item.id} className="flex flex-col justify-between">
                <CardHeader className="pb-2">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <CardTitle className="truncate text-sm">{item.title}</CardTitle>
                      <p className="truncate font-mono text-[11px] text-muted-foreground">
                        {item.suggested_name}
                      </p>
                    </div>
                    {item.installed ? (
                      onOpenTab ? (
                        <button
                          type="button"
                          className="shrink-0"
                          onClick={() => onOpenTab(KIND_TO_TAB[item.kind])}
                        >
                          <Badge variant="secondary" className="gap-1 hover:bg-secondary/80">
                            <CheckIcon className="size-3" />
                            {t("capabilities:marketplace.installed")}
                          </Badge>
                        </button>
                      ) : (
                        <Badge variant="secondary" className="shrink-0 gap-1">
                          <CheckIcon className="size-3" />
                          {t("capabilities:marketplace.installed")}
                        </Badge>
                      )
                    ) : null}
                  </div>
                  <CardDescription className="line-clamp-2 text-xs">
                    {item.description}
                  </CardDescription>
                </CardHeader>
                <CardContent className="pb-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    {item.category ? (
                      <Badge variant="outline" className="text-[11px]">
                        {item.category}
                      </Badge>
                    ) : null}
                    {item.mcp_remote ? (
                      <Badge variant="outline" className="text-[11px]">
                        {t("capabilities:marketplace.transportRemote")}
                      </Badge>
                    ) : null}
                    {item.mcp_stdio ? (
                      <Badge variant="outline" className="text-[11px]">
                        {t("capabilities:marketplace.transportStdio")}
                      </Badge>
                    ) : null}
                    {item.stars ? (
                      <span className="text-[11px] text-muted-foreground tabular-nums">
                        {t("capabilities:marketplace.stars", { count: item.stars })}
                      </span>
                    ) : null}
                    {item.installs ? (
                      <span className="text-[11px] text-muted-foreground tabular-nums">
                        {t("capabilities:marketplace.installs", { count: item.installs })}
                      </span>
                    ) : null}
                  </div>
                </CardContent>
                <CardFooter className="justify-between gap-2 border-t pt-3">
                  {item.repository_url || item.homepage_url ? (
                    <a
                      href={item.repository_url || item.homepage_url}
                      target="_blank"
                      rel="noreferrer"
                      className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
                    >
                      <ExternalLinkIcon className="size-3" />
                      {t("capabilities:marketplace.repoLink")}
                    </a>
                  ) : (
                    <span />
                  )}
                  <Button
                    type="button"
                    size="sm"
                    variant={item.installed ? "outline" : "default"}
                    onClick={() => setInstalling(item)}
                  >
                    <DownloadIcon data-icon="inline-start" />
                    {item.installed
                      ? t("capabilities:marketplace.reinstall")
                      : t("capabilities:marketplace.install")}
                  </Button>
                </CardFooter>
              </Card>
            ))}
          </div>

          <div className="flex items-center justify-end gap-2">
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={cursorStack.length === 0}
              onClick={() => setCursorStack((prev) => prev.slice(0, -1))}
            >
              {t("capabilities:marketplace.prevPage")}
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={!query.data?.next_page_token}
              onClick={() => {
                const next = query.data?.next_page_token;
                if (next) setCursorStack((prev) => [...prev, next]);
              }}
            >
              {t("capabilities:marketplace.nextPage")}
            </Button>
          </div>
        </>
      )}

      {installing ? (
        <MarketplaceInstallDialog
          key={installing.id}
          tenant={tenant}
          item={installing}
          onClose={() => setInstalling(null)}
          onInstalled={(res) => {
            if (res.status === "pending_review") onOpenTab?.("plugins");
          }}
        />
      ) : null}
    </div>
  );
}

function MarketplaceInstallDialog({
  tenant,
  item,
  onClose,
  onInstalled,
}: {
  tenant: string;
  item: MarketplaceItem;
  onClose: () => void;
  onInstalled?: (res: InstallResult) => void;
}) {
  const { t } = useTranslation(["capabilities", "common"]);
  const id = useId();
  const secrets = useQuery(secretsQuery(tenant, { scope: "tenant" }));
  const selectableSecrets = (secrets.data?.items ?? []).filter((s) => s.type !== "api_key");

  const [name, setName] = useState(item.suggested_name);
  const [mode, setMode] = useState<"default" | "optional">(
    item.kind === "plugin" ? "optional" : "default",
  );
  const [mcpTransport, setMcpTransport] = useState<"remote" | "stdio">(
    item.mcp_remote ? "remote" : "stdio",
  );
  const [deliveryMode, setDeliveryMode] = useState<"direct" | "gateway">("gateway");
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
          scope: "tenant",
          name: name.trim(),
          mode,
          ...(item.kind === "mcp" ? { mcp_transport: mcpTransport } : {}),
          ...(item.kind === "mcp" && mcpTransport === "remote"
            ? { delivery_mode: deliveryMode }
            : {}),
          ...(bindings.length > 0 ? { bindings } : {}),
        },
      });
    },
    invalidate: [capKeys.all(tenant)],
    success: (res) =>
      res.status === "pending_review"
        ? t("capabilities:marketplace.dialog.pluginPendingToast", { name: res.name })
        : t("capabilities:marketplace.dialog.installedToast", { name: res.name }),
    onSuccess: (res) => {
      onClose();
      onInstalled?.(res);
    },
  });

  return (
    <Dialog open onOpenChange={(o) => !o && !install.isPending && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {t("capabilities:marketplace.dialog.title", { name: item.title })}
          </DialogTitle>
        </DialogHeader>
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
          </Field>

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
                      <Badge variant="destructive" className="h-4 px-1 text-[10px]">
                        {t("capabilities:marketplace.dialog.requiredTag")}
                      </Badge>
                    ) : null}
                    {p.secret ? (
                      <Badge variant="secondary" className="h-4 px-1 text-[10px]">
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
        </FieldGroup>
      </DialogContent>
    </Dialog>
  );
}
