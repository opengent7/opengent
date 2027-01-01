import type { components } from "@opengent/sdk";
import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { InfoIcon, MoreHorizontalIcon, PlusIcon, TerminalIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { ConfirmDialog } from "~/components/ConfirmDialog";
import { DataTable } from "~/components/DataTable";
import { ErrorAlert } from "~/components/ErrorAlert";
import { StatusBadge } from "~/components/StatusBadge";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "~/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "~/components/ui/dropdown-menu";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import {
  BINARY_PLATFORMS,
  type BinaryPlatform,
  type BinaryRow,
  buildPackages,
} from "~/features/agents/packages";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { platformKeys, runtimeCliOverridesQuery } from "~/features/platform/api";
import { ReasonDialog } from "~/features/platform/components/ReasonDialog";
import { useApiMutation } from "~/hooks/useApiMutation";
import { useDirtyGuard } from "~/hooks/useDirtyGuard";
import { useTimeZoneFormats } from "~/hooks/useTimeZoneFormats";

type Override = components["schemas"]["RuntimeCliOverride"];
type CreateOverride = components["schemas"]["CreateRuntimeCliOverrideRequest"];
export type CliOverrideDriver = CreateOverride["driver"];

const DRIVERS: readonly CliOverrideDriver[] = [
  "claudeAgent",
  "codex",
  "opencode",
  "pi",
  "antigravity",
];
const DRIVER_DISPLAY_NAMES: Record<CliOverrideDriver, string> = {
  claudeAgent: "Claude Code",
  codex: "Codex",
  opencode: "OpenCode",
  pi: "Pi",
  antigravity: "Antigravity",
};
function formatDriverLabel(driver: string): string {
  const display = DRIVER_DISPLAY_NAMES[driver as CliOverrideDriver];
  return display ? `${display} (${driver})` : driver;
}
const SEMVER_RE = /^\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$/;

export type RuntimeCliOverridesSectionProps = {
  filterDriver?: CliOverrideDriver;
  readOnly?: boolean;
  title?: string;
  description?: string;
  invalidateKeys?: readonly (readonly unknown[])[];
  npmPackage?: string | null;
};

export function RuntimeCliOverridesSection({
  filterDriver,
  readOnly = false,
  title,
  description,
  invalidateKeys = [],
  npmPackage,
}: RuntimeCliOverridesSectionProps = {}) {
  const { t } = useTranslation(["platform", "common"]);
  const { formatDateTime } = useTimeZoneFormats();
  const query = useQuery(runtimeCliOverridesQuery());
  const [adding, setAdding] = useState(false);
  const [blocking, setBlocking] = useState<Override | null>(null);
  const [deleting, setDeleting] = useState<Override | null>(null);

  const invalidate = [platformKeys.cliOverrides(), ...invalidateKeys];

  const block = useApiMutation({
    mutationFn: (v: { item: Override; reason: string }) =>
      api.platform.blockRuntimeCliOverride({
        path: { override: v.item.id },
        body: { reason: v.reason },
      }),
    invalidate,
    success: (_, v) =>
      t("platform:runtimes.cliOverrides.blocked", {
        driver: v.item.driver,
        version: v.item.version,
      }),
  });

  const remove = useApiMutation({
    mutationFn: (item: Override) =>
      api.platform.deleteRuntimeCliOverride({ path: { override: item.id } }),
    invalidate,
    success: (_, item) =>
      t("platform:runtimes.cliOverrides.deleted", {
        driver: item.driver,
        version: item.version,
      }),
  });

  const filteredItems = query.data?.items
    ? filterDriver
      ? query.data.items.filter((item) => item.driver === filterDriver)
      : query.data.items
    : undefined;

  const columns: ColumnDef<Override>[] = [
    ...(filterDriver
      ? []
      : [
          {
            id: "driver",
            header: t("platform:runtimes.cliOverrides.driver"),
            cell: ({ row }) => (
              <div className="flex flex-col">
                {readOnly ? (
                  <Link
                    to="/platform/agents"
                    search={{ agent: row.original.key }}
                    className="font-medium hover:underline"
                  >
                    {formatDriverLabel(row.original.driver)}
                  </Link>
                ) : (
                  <span className="font-medium">{formatDriverLabel(row.original.driver)}</span>
                )}
                <span className="font-mono text-xs text-muted-foreground">
                  {row.original.key} / {row.original.bin}
                </span>
              </div>
            ),
          } satisfies ColumnDef<Override>,
        ]),
    {
      id: "version",
      header: t("platform:runtimes.cliOverrides.version"),
      cell: ({ row }) => <span className="font-mono">{row.original.version}</span>,
    },
    {
      id: "packages",
      header: t("platform:runtimes.cliOverrides.packages"),
      meta: { label: t("platform:runtimes.cliOverrides.packages") },
      cell: ({ row }) => {
        const pkgs = row.original.packages;
        if (pkgs.npm) {
          return <span className="font-mono text-xs">{pkgs.npm}</span>;
        }
        const archs = Object.keys(pkgs.binary ?? {});
        return (
          <span className="font-mono text-xs text-muted-foreground">
            {archs.length > 0 ? archs.join(", ") : "—"}
          </span>
        );
      },
    },
    {
      id: "status",
      header: t("platform:runtimes.cliOverrides.status"),
      cell: ({ row }) => (
        <div className="flex flex-col gap-0.5">
          <StatusBadge kind="runtime" status={row.original.status} className="w-fit" />
          {row.original.blocked_reason ? (
            <span
              className="max-w-52 truncate text-xs text-muted-foreground"
              title={row.original.blocked_reason}
            >
              {row.original.blocked_reason}
            </span>
          ) : null}
        </div>
      ),
    },
    {
      id: "created",
      header: t("platform:agents.created"),
      meta: { label: t("platform:agents.created") },
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-xs text-muted-foreground tabular-nums">
          {formatDateTime(row.original.created_at)}
        </span>
      ),
    },
    ...(readOnly
      ? []
      : [
          {
            id: "actions",
            header: () => <span className="sr-only">{t("common:table.actions")}</span>,
            meta: { className: "w-10" },
            cell: ({ row }) => {
              const item = row.original;
              return (
                <DropdownMenu>
                  <DropdownMenuTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        disabled={block.isPending || remove.isPending}
                        aria-label={t("platform:actionsFor", {
                          name: `${item.driver} ${item.version}`,
                        })}
                      />
                    }
                  >
                    <MoreHorizontalIcon />
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end" className="w-40">
                    {item.status === "published" ? (
                      <>
                        <DropdownMenuGroup>
                          <DropdownMenuItem onClick={() => setBlocking(item)}>
                            {t("platform:runtimes.cliOverrides.block")}
                          </DropdownMenuItem>
                        </DropdownMenuGroup>
                        <DropdownMenuSeparator />
                      </>
                    ) : null}
                    <DropdownMenuGroup>
                      <DropdownMenuItem variant="destructive" onClick={() => setDeleting(item)}>
                        {t("platform:runtimes.cliOverrides.delete")}
                      </DropdownMenuItem>
                    </DropdownMenuGroup>
                  </DropdownMenuContent>
                </DropdownMenu>
              );
            },
          } satisfies ColumnDef<Override>,
        ]),
  ];

  return (
    <div className="flex flex-col gap-4">
      {readOnly ? (
        <Alert>
          <InfoIcon />
          <AlertDescription className="flex flex-wrap items-center justify-between gap-2">
            <span>{t("platform:runtimes.cliOverrides.readOnlyBanner")}</span>
            <Button
              size="sm"
              variant="outline"
              nativeButton={false}
              render={<Link to="/platform/agents" />}
            >
              {t("platform:runtimes.cliOverrides.manageInCatalog")}
            </Button>
          </AlertDescription>
        </Alert>
      ) : null}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-col gap-0.5">
          <h2 className="text-sm font-medium">
            {title ?? t("platform:runtimes.cliOverrides.title")}
          </h2>
          <p className="text-xs text-muted-foreground">
            {description ?? t("platform:runtimes.cliOverrides.description")}
          </p>
        </div>
        {readOnly ? null : (
          <Button size="sm" onClick={() => setAdding(true)}>
            <PlusIcon data-icon="inline-start" />
            {t("platform:runtimes.cliOverrides.add")}
          </Button>
        )}
      </div>
      <DataTable
        columns={columns}
        data={filteredItems}
        isPending={query.isPending}
        isRefreshing={query.isFetching && !query.isPending}
        error={query.error}
        onRetry={() => void query.refetch()}
        getRowId={(r) => r.id}
        empty={{
          icon: TerminalIcon,
          title: t("platform:runtimes.cliOverrides.empty"),
          description: t("platform:runtimes.cliOverrides.emptyDescription"),
          action: readOnly ? undefined : (
            <Button size="sm" onClick={() => setAdding(true)}>
              <PlusIcon data-icon="inline-start" />
              {t("platform:runtimes.cliOverrides.emptyAction")}
            </Button>
          ),
        }}
      />
      {adding && !readOnly ? (
        <AddCliOverrideDialog
          lockedDriver={filterDriver}
          npmPackage={npmPackage}
          invalidateKeys={invalidate}
          onClose={() => setAdding(false)}
        />
      ) : null}
      {blocking ? (
        <ReasonDialog
          title={t("platform:runtimes.cliOverrides.blockTitle", {
            driver: blocking.driver,
            version: blocking.version,
          })}
          description={t("platform:runtimes.cliOverrides.blockDescription")}
          label={t("platform:reason")}
          confirmLabel={t("platform:runtimes.cliOverrides.block")}
          onConfirm={(reason) => block.mutateAsync({ item: blocking, reason })}
          onClose={() => setBlocking(null)}
        />
      ) : null}
      {deleting ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => !open && setDeleting(null)}
          title={t("platform:runtimes.cliOverrides.deleteTitle", {
            driver: deleting.driver,
            version: deleting.version,
          })}
          description={t("platform:runtimes.cliOverrides.deleteDescription")}
          confirmLabel={t("platform:runtimes.cliOverrides.delete")}
          destructive
          onConfirm={() => remove.mutateAsync(deleting)}
        />
      ) : null}
    </div>
  );
}

function AddCliOverrideDialog({
  lockedDriver,
  npmPackage: npmPackageProp,
  invalidateKeys,
  onClose,
}: {
  lockedDriver?: CliOverrideDriver;
  npmPackage?: string | null;
  invalidateKeys: readonly (readonly unknown[])[];
  onClose: () => void;
}) {
  const { t } = useTranslation(["platform", "common"]);
  const initialDriver = lockedDriver ?? "claudeAgent";
  const [driver, setDriver] = useState<CliOverrideDriver>(initialDriver);
  const [version, setVersion] = useState("");
  const [dist, setDist] = useState<"npm" | "binary">(npmPackageProp === null ? "binary" : "npm");
  const [npm, setNpm] = useState("");
  const [integrity, setIntegrity] = useState("");
  const [binary, setBinary] = useState<Record<BinaryPlatform, BinaryRow>>({
    "linux-x64": { url: "", checksum: "", command: "" },
    "linux-arm64": { url: "", checksum: "", command: "" },
  });

  const knownPackage = lockedDriver && driver === lockedDriver ? npmPackageProp : undefined;
  const binaryOnly = knownPackage === null;
  const npmPackage = knownPackage ?? undefined;
  const effectiveDist: "npm" | "binary" = binaryOnly ? "binary" : dist;

  const setRow = (platform: BinaryPlatform, field: keyof BinaryRow, val: string) =>
    setBinary((prev) => ({ ...prev, [platform]: { ...prev[platform], [field]: val.trim() } }));

  const validVersion = version.length > 0 && version.length <= 64 && SEMVER_RE.test(version);
  const pkgResult = buildPackages(
    effectiveDist === "npm" ? { kind: "npm", npm, integrity } : { kind: "binary", binary },
    version,
    npmPackage,
  );
  const hasPkgInput =
    effectiveDist === "npm"
      ? npm !== "" || integrity !== ""
      : BINARY_PLATFORMS.some(
          (p) =>
            binary[p].url !== "" || (binary[p].checksum ?? "") !== "" || binary[p].command !== "",
        );
  const pkgError = !pkgResult.ok && hasPkgInput ? pkgResult.error : undefined;

  const create = useApiMutation({
    mutationFn: () => {
      if (!pkgResult.ok) {
        return Promise.reject(new Error(t(`platform:agents.packages.errors.${pkgResult.error}`)));
      }
      return api.platform.createRuntimeCliOverride({
        body: { driver, version, packages: pkgResult.value },
      });
    },
    invalidate: [...invalidateKeys],
    success: () => t("platform:runtimes.cliOverrides.added", { driver, version }),
    onSuccess: onClose,
    toastError: false,
  });

  const dirty =
    version !== "" ||
    npm !== "" ||
    integrity !== "" ||
    BINARY_PLATFORMS.some(
      (p) => binary[p].url !== "" || (binary[p].checksum ?? "") !== "" || binary[p].command !== "",
    );
  const guard = useDirtyGuard({ dirty, blocked: create.isPending, onClose });

  return (
    <Dialog open onOpenChange={guard.onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{t("platform:runtimes.cliOverrides.addTitle")}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          {create.error ? <ErrorAlert error={create.error} /> : null}
          <div className="grid gap-3 sm:grid-cols-2">
            <Field>
              <FieldLabel>{t("platform:runtimes.cliOverrides.driver")}</FieldLabel>
              <OptionSelect
                label={t("platform:runtimes.cliOverrides.driver")}
                value={driver}
                disabled={Boolean(lockedDriver)}
                options={DRIVERS.map((d) => ({ value: d, label: formatDriverLabel(d) }))}
                onChange={(v) => setDriver(v as CliOverrideDriver)}
              />
            </Field>
            <Field data-invalid={version !== "" && !validVersion}>
              <FieldLabel htmlFor="cli-override-version">
                {t("platform:runtimes.cliOverrides.version")}
              </FieldLabel>
              <Input
                id="cli-override-version"
                className="font-mono"
                placeholder="2.4.7"
                maxLength={64}
                aria-invalid={version !== "" && !validVersion}
                value={version}
                onChange={(e) => setVersion(e.target.value.trim())}
              />
              {version !== "" && !validVersion ? (
                <FieldError>{t("platform:agents.validation.semver")}</FieldError>
              ) : null}
            </Field>
          </div>
          <Field>
            <FieldLabel>{t("platform:agents.packages.distribution")}</FieldLabel>
            <OptionSelect
              label={t("platform:agents.packages.distribution")}
              value={effectiveDist}
              disabled={binaryOnly}
              options={[
                ...(binaryOnly ? [] : [{ value: "npm", label: t("platform:agents.packages.npm") }]),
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
              <Field data-invalid={pkgError === "npmSpec"}>
                <FieldLabel htmlFor="cli-override-npm">
                  {t("platform:agents.packages.npmSpec")}
                </FieldLabel>
                <Input
                  id="cli-override-npm"
                  className="font-mono"
                  maxLength={512}
                  placeholder={`${npmPackage ?? "@scope/cli"}@${version || "2.4.7"}`}
                  aria-invalid={pkgError === "npmSpec"}
                  value={npm}
                  onChange={(e) => setNpm(e.target.value.trim())}
                />
                {pkgError === "npmSpec" ? (
                  <FieldError>{t("platform:agents.packages.errors.npmSpec")}</FieldError>
                ) : null}
              </Field>
              <Field data-invalid={pkgError === "integrity"}>
                <FieldLabel htmlFor="cli-override-integrity">
                  {t("platform:agents.packages.integrity")}
                </FieldLabel>
                <Input
                  id="cli-override-integrity"
                  className="font-mono"
                  placeholder="sha512-…"
                  aria-invalid={pkgError === "integrity"}
                  value={integrity}
                  onChange={(e) => setIntegrity(e.target.value.trim())}
                />
                <FieldDescription>{t("platform:agents.packages.integrityHelp")}</FieldDescription>
                {pkgError === "integrity" ? (
                  <FieldError>{t("platform:agents.packages.errors.integrity")}</FieldError>
                ) : null}
              </Field>
            </>
          ) : (
            <>
              {BINARY_PLATFORMS.map((platform) => (
                <div key={platform} className="flex flex-col gap-2 rounded-lg bg-muted/30 p-3">
                  <span className="font-mono text-xs font-medium text-foreground">{platform}</span>
                  <Field>
                    <FieldLabel htmlFor={`cli-override-bin-${platform}-url`}>
                      {t("platform:agents.packages.urlLabel")}
                    </FieldLabel>
                    <Input
                      id={`cli-override-bin-${platform}-url`}
                      className="font-mono"
                      maxLength={512}
                      placeholder="https://…"
                      aria-label={t("platform:agents.packages.url", { platform })}
                      value={binary[platform].url}
                      onChange={(e) => setRow(platform, "url", e.target.value)}
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor={`cli-override-bin-${platform}-checksum`}>
                      {t("platform:agents.packages.checksumLabel")}
                    </FieldLabel>
                    <Input
                      id={`cli-override-bin-${platform}-checksum`}
                      className="font-mono"
                      maxLength={512}
                      placeholder={t("platform:agents.packages.checksumPlaceholder")}
                      aria-label={t("platform:agents.packages.checksum", { platform })}
                      value={binary[platform].checksum ?? ""}
                      onChange={(e) => setRow(platform, "checksum", e.target.value)}
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor={`cli-override-bin-${platform}-command`}>
                      {t("platform:agents.packages.commandLabel")}
                    </FieldLabel>
                    <Input
                      id={`cli-override-bin-${platform}-command`}
                      className="font-mono"
                      maxLength={512}
                      placeholder={driver === "antigravity" ? "antigravity" : "bin/cli"}
                      aria-label={t("platform:agents.packages.command", { platform })}
                      value={binary[platform].command}
                      onChange={(e) => setRow(platform, "command", e.target.value)}
                    />
                  </Field>
                </div>
              ))}
              {pkgError ? (
                <FieldError>{t(`platform:agents.packages.errors.${pkgError}`)}</FieldError>
              ) : null}
            </>
          )}
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" disabled={create.isPending} onClick={guard.requestClose}>
            {t("common:actions.cancel")}
          </Button>
          <Button
            disabled={!validVersion || !pkgResult.ok || create.isPending}
            onClick={() => create.mutate()}
          >
            {create.isPending ? <Spinner data-icon="inline-start" /> : null}
            {t("common:actions.add")}
          </Button>
        </DialogFooter>
      </DialogContent>
      <ConfirmDialog {...guard.confirmProps} />
    </Dialog>
  );
}
