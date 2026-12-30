import {
  CircleCheckIcon,
  CircleIcon,
  KeyRoundIcon,
  LogInIcon,
  PencilIcon,
  PlusIcon,
  RefreshCwIcon,
  Trash2Icon,
  XIcon,
} from "~/components/icons";
import { Fragment, memo, type RefObject, useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { StatusBadge } from "~/components/StatusBadge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Spinner } from "~/components/ui/spinner";
import {
  type GatewayAccount,
  MAX_ACCOUNT_CONCURRENCY,
  MAX_ACCOUNT_RPM,
} from "~/features/model-gateway/api";
import { SubscriptionQuotaSummary } from "~/features/model-gateway/components/SubscriptionQuotaSummary";
import { parseBulkApiKeys } from "~/features/model-gateway/modelFamilies";
import type {
  ProviderAccountsController,
  ProviderDraftAccount,
} from "~/features/model-gateway/useProviderAccounts";
import { useRowWindow } from "~/hooks/useRowWindow";
import { maskSecretLast4 } from "~/lib/format";
import { cn } from "~/lib/utils";

const ACCOUNTS_VIRTUAL_THRESHOLD = 40;
const ACCOUNTS_VIEWPORT_HEIGHT = 384;
const ACCOUNT_ROW_HEIGHT = 48;
const SUBSCRIPTION_ROW_HEIGHT = 80;
const DRAFT_LIMITS_ROW_HEIGHT = 84;

export type ProviderRebindAccountsState = {
  active: boolean;
  accountKeys: Record<string, string>;
  extraAccounts: {
    id: string;
    account_label: string;
    credential_last4: string;
    auth_kind: "api_key";
  }[];
  showDraftRows: boolean;
  onAccountKeyChange: (accountId: string, val: string) => void;
  onAddDraftRow: () => void;
  onRemoveDraftRow: (tempId: string) => void;
};

type ProviderAccountsSectionProps = {
  editing: boolean;
  savePending: boolean;
  accounts: ProviderAccountsController;
  rebind?: ProviderRebindAccountsState;
  isSubscriptionProvider?: boolean;
  onStartDeviceSignIn?: (initialLabel?: string) => void;
  onRefreshUsage?: (account: GatewayAccount) => void;
  refreshingAccountId?: string | null;
};

type ExistingRowActions = {
  onToggleAccountStatus: (acc: GatewayAccount) => void;
  onToggleRotate: (acc: GatewayAccount) => void;
  onRotateKeyValueChange: (val: string) => void;
  onSaveRotateKey: (accountId: string, apiKey: string) => void;
  onCancelRotate: () => void;
  onToggleEditLimits: (acc: GatewayAccount) => void;
  onEditLabelValueChange: (val: string) => void;
  onEditConcValueChange: (val: string) => void;
  onEditRpmValueChange: (val: string) => void;
  onSaveLimits: (v: { accountId: string; label: string; conc: string; rpm: string }) => void;
  onRequestDeleteAccount: (acc: GatewayAccount) => void;
  onStartDeviceSignIn?: (initialLabel?: string) => void;
  onRefreshUsage?: (account: GatewayAccount) => void;
};

type RebindRowActions = {
  onAccountKeyChange: (accountId: string, val: string) => void;
  onRequestDeleteAccount: (acc: GatewayAccount) => void;
};

type DraftRowActions = {
  onDraftLabelChange: (tempId: string, val: string) => void;
  onDraftKeyChange: (tempId: string, val: string) => void;
  onDraftConcChange: (tempId: string, val: string) => void;
  onDraftRpmChange: (tempId: string, val: string) => void;
  onRemove: (tempId: string) => void;
};

function computeWindowWithPinnedIndices(
  totalCount: number,
  startIndex: number,
  endIndex: number,
  pinnedIndices: readonly number[],
): number[] {
  const indexSet = new Set<number>();
  for (let i = startIndex; i < endIndex; i += 1) {
    indexSet.add(i);
  }
  for (const idx of pinnedIndices) {
    if (idx >= 0 && idx < totalCount) {
      indexSet.add(idx);
    }
  }
  return Array.from(indexSet).sort((a, b) => a - b);
}

type ExistingAccountRowProps = {
  acc: GatewayAccount;
  isSubscriptionProvider: boolean;
  canRefreshUsage: boolean;
  canStartDeviceSignIn: boolean;
  isRefreshing: boolean;
  isRotating: boolean;
  rotateKeyValue: string;
  rotatePending: boolean;
  isEditingLimits: boolean;
  editLabelValue: string;
  editConcValue: string;
  editRpmValue: string;
  saveLimitsPending: boolean;
  pinned: boolean;
  bordered: boolean;
  actionsRef: RefObject<ExistingRowActions>;
};

const ExistingAccountRow = memo(function ExistingAccountRow({
  acc,
  isSubscriptionProvider,
  canRefreshUsage,
  canStartDeviceSignIn,
  isRefreshing,
  isRotating,
  rotateKeyValue,
  rotatePending,
  isEditingLimits,
  editLabelValue,
  editConcValue,
  editRpmValue,
  saveLimitsPending,
  pinned,
  bordered,
  actionsRef,
}: ExistingAccountRowProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const active = acc.status === "active";
  const hasLimits = acc.limits.max_concurrency != null || acc.limits.max_rpm != null;

  return (
    <div
      data-account-id={acc.id}
      data-pinned={pinned ? "true" : undefined}
      className={cn(
        "flex flex-col gap-2 px-3 py-2.5",
        bordered && "border-b last:border-b-0",
        pinned && "sticky top-0 bottom-0 z-10 bg-card shadow-xs",
      )}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <button
            type="button"
            className="text-muted-foreground transition-colors hover:text-foreground"
            title={
              active
                ? t("modelGateway:providerEditor.accountActive")
                : t("modelGateway:providerEditor.accountDisabled")
            }
            onClick={() => actionsRef.current.onToggleAccountStatus(acc)}
          >
            {active ? (
              <CircleCheckIcon className="size-4 text-success" />
            ) : (
              <CircleIcon className="size-4" />
            )}
          </button>
          <span className="font-mono text-xs font-medium">
            {maskSecretLast4(acc.credential_last4)}
          </span>
          <span className="truncate text-xs text-muted-foreground">{acc.account_label}</span>
          <button
            type="button"
            className="rounded px-1.5 py-0.5 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
            onClick={() => actionsRef.current.onToggleEditLimits(acc)}
          >
            {hasLimits
              ? t("modelGateway:accounts.limitsSummary", {
                  concurrency:
                    acc.limits.max_concurrency === 0
                      ? t("modelGateway:accounts.limitUnlimited")
                      : (acc.limits.max_concurrency ?? t("modelGateway:accounts.limitDefault")),
                  rpm:
                    acc.limits.max_rpm === 0
                      ? t("modelGateway:accounts.limitUnlimited")
                      : (acc.limits.max_rpm ?? t("modelGateway:accounts.limitDefault")),
                })
              : t("modelGateway:providerEditor.limitsUnlimited")}
          </button>
        </div>
        <div className="flex items-center gap-1">
          <StatusBadge kind="gatewayAccount" status={acc.status} />
          {isSubscriptionProvider ? (
            <>
              {canRefreshUsage ? (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("modelGateway:accounts.refreshUsage")}
                  disabled={isRefreshing}
                  onClick={() => actionsRef.current.onRefreshUsage?.(acc)}
                >
                  {isRefreshing ? (
                    <Spinner className="size-3.5" />
                  ) : (
                    <RefreshCwIcon className="size-3.5" />
                  )}
                </Button>
              ) : null}
              {(acc.status === "error" || acc.last_error_code) && canStartDeviceSignIn ? (
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="h-7 px-2 text-xs"
                  onClick={() => actionsRef.current.onStartDeviceSignIn?.(acc.account_label)}
                >
                  {t("modelGateway:accounts.reLogin")}
                </Button>
              ) : null}
            </>
          ) : acc.auth_kind === "api_key" || acc.auth_kind === "service_token" ? (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={t("modelGateway:accounts.rotate")}
              onClick={() => actionsRef.current.onToggleRotate(acc)}
            >
              <PencilIcon className="size-3.5" />
            </Button>
          ) : null}
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={t("common:actions.delete")}
            onClick={() => actionsRef.current.onRequestDeleteAccount(acc)}
          >
            <Trash2Icon className="size-3.5 text-muted-foreground hover:text-destructive" />
          </Button>
        </div>
      </div>

      {isSubscriptionProvider ? (
        <div className="pl-6">
          <SubscriptionQuotaSummary account={acc} compact />
        </div>
      ) : null}

      {isRotating ? (
        <div className="flex items-center gap-2 pl-6">
          <Input
            type="password"
            autoComplete="off"
            className="h-8 flex-1 font-mono text-xs"
            placeholder={t("modelGateway:currentKey", {
              last4: acc.credential_last4,
            })}
            value={rotateKeyValue}
            onChange={(e) => actionsRef.current.onRotateKeyValueChange(e.target.value)}
          />
          <Button
            type="button"
            size="sm"
            disabled={!rotateKeyValue.trim() || rotatePending}
            onClick={() => actionsRef.current.onSaveRotateKey(acc.id, rotateKeyValue.trim())}
          >
            {t("common:actions.save")}
          </Button>
          <Button
            type="button"
            size="sm"
            variant="ghost"
            onClick={() => actionsRef.current.onCancelRotate()}
          >
            <XIcon className="size-3.5" />
          </Button>
        </div>
      ) : null}

      {isEditingLimits ? (
        <div className="flex flex-wrap items-center gap-2 pl-6">
          <Input
            className="h-8 w-36 text-xs"
            aria-label={t("modelGateway:accounts.fields.label")}
            placeholder={t("modelGateway:accounts.fields.label")}
            value={editLabelValue}
            onChange={(e) => actionsRef.current.onEditLabelValueChange(e.target.value)}
          />
          <Input
            type="number"
            min={0}
            max={MAX_ACCOUNT_CONCURRENCY}
            className="h-8 w-32 text-xs"
            placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
            value={editConcValue}
            onChange={(e) => actionsRef.current.onEditConcValueChange(e.target.value)}
          />
          <Input
            type="number"
            min={0}
            max={MAX_ACCOUNT_RPM}
            className="h-8 w-32 text-xs"
            placeholder={t("modelGateway:accounts.fields.maxRpm")}
            value={editRpmValue}
            onChange={(e) => actionsRef.current.onEditRpmValueChange(e.target.value)}
          />
          <Button
            type="button"
            size="sm"
            disabled={saveLimitsPending}
            onClick={() =>
              actionsRef.current.onSaveLimits({
                accountId: acc.id,
                label: editLabelValue,
                conc: editConcValue,
                rpm: editRpmValue,
              })
            }
          >
            {t("common:actions.save")}
          </Button>
        </div>
      ) : null}
    </div>
  );
});

type ExistingAccountsListProps = {
  existingAccounts: readonly GatewayAccount[];
  isSubscriptionProvider: boolean;
  canRefreshUsage: boolean;
  canStartDeviceSignIn: boolean;
  refreshingAccountId: string | null | undefined;
  rotatingAccountId: string | null;
  rotateKeyValue: string;
  rotatePending: boolean;
  editingLimitsId: string | null;
  editLabelValue: string;
  editConcValue: string;
  editRpmValue: string;
  saveLimitsPending: boolean;
  actionsRef: RefObject<ExistingRowActions>;
};

const ExistingAccountsList = memo(function ExistingAccountsList({
  existingAccounts,
  isSubscriptionProvider,
  canRefreshUsage,
  canStartDeviceSignIn,
  refreshingAccountId,
  rotatingAccountId,
  rotateKeyValue,
  rotatePending,
  editingLimitsId,
  editLabelValue,
  editConcValue,
  editRpmValue,
  saveLimitsPending,
  actionsRef,
}: ExistingAccountsListProps) {
  const rowHeight = isSubscriptionProvider ? SUBSCRIPTION_ROW_HEIGHT : ACCOUNT_ROW_HEIGHT;
  const {
    range,
    ref: scroller,
    enabled: virtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    existingAccounts.length,
    rowHeight,
    ACCOUNTS_VIEWPORT_HEIGHT,
    ACCOUNTS_VIRTUAL_THRESHOLD,
  );

  if (existingAccounts.length === 0) return null;

  const renderRow = (acc: GatewayAccount, pinned: boolean, bordered: boolean) => {
    const isRotating = rotatingAccountId === acc.id;
    const isEditingLimits = editingLimitsId === acc.id;
    return (
      <ExistingAccountRow
        key={acc.id}
        acc={acc}
        isSubscriptionProvider={isSubscriptionProvider}
        canRefreshUsage={canRefreshUsage}
        canStartDeviceSignIn={canStartDeviceSignIn}
        isRefreshing={refreshingAccountId === acc.id}
        isRotating={isRotating}
        rotateKeyValue={isRotating ? rotateKeyValue : ""}
        rotatePending={isRotating && rotatePending}
        isEditingLimits={isEditingLimits}
        editLabelValue={isEditingLimits ? editLabelValue : ""}
        editConcValue={isEditingLimits ? editConcValue : ""}
        editRpmValue={isEditingLimits ? editRpmValue : ""}
        saveLimitsPending={isEditingLimits && saveLimitsPending}
        pinned={pinned}
        bordered={bordered}
        actionsRef={actionsRef}
      />
    );
  };

  if (!virtualEnabled) {
    return (
      <div className="divide-y">{existingAccounts.map((acc) => renderRow(acc, false, false))}</div>
    );
  }

  const pinnedIndices: number[] = [];
  for (let i = 0; i < existingAccounts.length; i += 1) {
    const id = existingAccounts[i]!.id;
    if (id === rotatingAccountId || id === editingLimitsId) {
      pinnedIndices.push(i);
    }
  }
  const renderedIndices = computeWindowWithPinnedIndices(
    existingAccounts.length,
    range.startIndex,
    range.endIndex,
    pinnedIndices,
  );
  const lastIndex = renderedIndices[renderedIndices.length - 1] ?? -1;
  const trailingCount = Math.max(0, existingAccounts.length - 1 - lastIndex);

  return (
    <div
      ref={scroller}
      data-testid="existing-accounts-scroller"
      className="max-h-96 overflow-y-auto"
    >
      <div>
        {renderedIndices.map((idx, pos) => {
          const prevIdx = pos === 0 ? -1 : renderedIndices[pos - 1]!;
          const gapCount = idx - prevIdx - 1;
          const acc = existingAccounts[idx]!;
          const pinned = acc.id === rotatingAccountId || acc.id === editingLimitsId;
          return (
            <Fragment key={acc.id}>
              {gapCount > 0 ? (
                <div aria-hidden="true" style={{ height: gapCount * rowHeight }} />
              ) : null}
              {renderRow(acc, pinned, true)}
            </Fragment>
          );
        })}
        {trailingCount > 0 ? (
          <div aria-hidden="true" style={{ height: trailingCount * rowHeight }} />
        ) : null}
      </div>
    </div>
  );
});

type RebindItem =
  | { kind: "existing"; acc: GatewayAccount }
  | {
      kind: "extra";
      acc: ProviderRebindAccountsState["extraAccounts"][number];
    };

type RebindAccountRowProps = {
  item: RebindItem;
  keyValue: string;
  bordered: boolean;
  actionsRef: RefObject<RebindRowActions>;
};

const RebindAccountRow = memo(function RebindAccountRow({
  item,
  keyValue,
  bordered,
  actionsRef,
}: RebindAccountRowProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  if (item.kind === "extra") {
    const { acc } = item;
    return (
      <div
        className={cn(
          "flex flex-wrap items-center gap-2 px-3 py-2",
          bordered && "border-b last:border-b-0",
        )}
      >
        <KeyRoundIcon className="size-3.5 shrink-0 text-muted-foreground" />
        <span className="w-28 shrink-0 truncate text-xs font-medium">{acc.account_label}</span>
        <Input
          id={`mgw-rebind-acct-${acc.id}`}
          type="password"
          autoComplete="off"
          className="h-8 min-w-44 flex-1 font-mono text-xs"
          aria-label={acc.account_label}
          placeholder={t("modelGateway:providerEditor.rebindInlineKeyPlaceholder", {
            last4: acc.credential_last4,
          })}
          value={keyValue}
          onChange={(e) => actionsRef.current.onAccountKeyChange(acc.id, e.target.value)}
        />
      </div>
    );
  }

  const { acc } = item;
  const isOAuth = acc.auth_kind === "oauth_subscription" || acc.auth_kind === "device_code";
  return (
    <div
      className={cn(
        "flex flex-wrap items-center gap-2 px-3 py-2",
        bordered && "border-b last:border-b-0",
      )}
    >
      <KeyRoundIcon className="size-3.5 shrink-0 text-muted-foreground" />
      <span className="w-28 shrink-0 truncate text-xs font-medium">{acc.account_label}</span>
      {isOAuth ? (
        <span className="min-w-44 flex-1 text-xs text-muted-foreground">
          {t("modelGateway:providerEditor.rebindOAuthDiscardHint")}
        </span>
      ) : (
        <Input
          id={`mgw-rebind-acct-${acc.id}`}
          type="password"
          autoComplete="off"
          className="h-8 min-w-44 flex-1 font-mono text-xs"
          aria-label={acc.account_label}
          placeholder={
            acc.credential_last4
              ? t("modelGateway:providerEditor.rebindInlineKeyPlaceholder", {
                  last4: acc.credential_last4,
                })
              : t("modelGateway:providerEditor.keyInputPlaceholder")
          }
          value={keyValue}
          onChange={(e) => actionsRef.current.onAccountKeyChange(acc.id, e.target.value)}
        />
      )}
      <Button
        type="button"
        variant="ghost"
        size="icon-sm"
        aria-label={t("common:actions.delete")}
        onClick={() => actionsRef.current.onRequestDeleteAccount(acc)}
      >
        <Trash2Icon className="size-3.5 text-muted-foreground hover:text-destructive" />
      </Button>
    </div>
  );
});

type RebindAccountsListProps = {
  existingAccounts: readonly GatewayAccount[];
  extraAccounts: ProviderRebindAccountsState["extraAccounts"];
  accountKeys: Record<string, string>;
  actionsRef: RefObject<RebindRowActions>;
};

const RebindAccountsList = memo(function RebindAccountsList({
  existingAccounts,
  extraAccounts,
  accountKeys,
  actionsRef,
}: RebindAccountsListProps) {
  const items: RebindItem[] = [
    ...existingAccounts.map((acc) => ({ kind: "existing" as const, acc })),
    ...extraAccounts.map((acc) => ({ kind: "extra" as const, acc })),
  ];
  const {
    range,
    ref: scroller,
    enabled: virtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    items.length,
    ACCOUNT_ROW_HEIGHT,
    ACCOUNTS_VIEWPORT_HEIGHT,
    ACCOUNTS_VIRTUAL_THRESHOLD,
  );

  if (items.length === 0) return null;

  if (!virtualEnabled) {
    return (
      <div className="divide-y">
        {items.map((item) => (
          <RebindAccountRow
            key={item.acc.id}
            item={item}
            keyValue={accountKeys[item.acc.id] ?? ""}
            bordered={false}
            actionsRef={actionsRef}
          />
        ))}
      </div>
    );
  }

  return (
    <div ref={scroller} data-testid="rebind-accounts-scroller" className="max-h-96 overflow-y-auto">
      <div style={{ paddingTop: range.topSpacer, paddingBottom: range.bottomSpacer }}>
        {items.slice(range.startIndex, range.endIndex).map((item) => (
          <RebindAccountRow
            key={item.acc.id}
            item={item}
            keyValue={accountKeys[item.acc.id] ?? ""}
            bordered
            actionsRef={actionsRef}
          />
        ))}
      </div>
    </div>
  );
});

type DraftAccountRowProps = {
  acc: ProviderDraftAccount;
  idx: number;
  canRemove: boolean;
  showCreateLimits: boolean;
  bordered: boolean;
  actionsRef: RefObject<DraftRowActions>;
};

const DraftAccountRow = memo(function DraftAccountRow({
  acc,
  idx,
  canRemove,
  showCreateLimits,
  bordered,
  actionsRef,
}: DraftAccountRowProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  return (
    <div className={cn("flex flex-col gap-1.5 px-3 py-2", bordered && "border-b last:border-b-0")}>
      <div className="flex flex-wrap items-center gap-2">
        <KeyRoundIcon className="size-3.5 shrink-0 text-muted-foreground" />
        <Input
          className="h-8 w-28 text-xs"
          aria-label={`${t("modelGateway:accounts.fields.label")} ${idx + 1}`}
          placeholder={`Key ${idx + 1}`}
          value={acc.label}
          onChange={(e) => actionsRef.current.onDraftLabelChange(acc.tempId, e.target.value)}
        />
        <Input
          type="password"
          autoComplete="off"
          className="h-8 min-w-44 flex-1 font-mono text-xs"
          aria-label={`${t("modelGateway:accounts.fields.apiKey")} ${idx + 1}`}
          placeholder={t("modelGateway:providerEditor.keyInputPlaceholder")}
          value={acc.apiKey}
          onChange={(e) => actionsRef.current.onDraftKeyChange(acc.tempId, e.target.value)}
          onPaste={(e) => {
            const pasted = e.clipboardData.getData("text");
            if (!/[\r\n]/.test(pasted)) return;
            e.preventDefault();
            const start = e.currentTarget.selectionStart ?? acc.apiKey.length;
            const end = e.currentTarget.selectionEnd ?? acc.apiKey.length;
            const combined = acc.apiKey.slice(0, start) + pasted + acc.apiKey.slice(end);
            const parsed = parseBulkApiKeys(combined);
            actionsRef.current.onDraftKeyChange(
              acc.tempId,
              parsed.length > 1 ? combined : (parsed[0] ?? ""),
            );
          }}
        />
        {canRemove ? (
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={t("common:actions.delete")}
            onClick={() => actionsRef.current.onRemove(acc.tempId)}
          >
            <XIcon className="size-3.5" />
          </Button>
        ) : null}
      </div>
      {showCreateLimits ? (
        <div className="flex flex-wrap items-center gap-2 pl-5">
          <Input
            type="number"
            min={0}
            max={MAX_ACCOUNT_CONCURRENCY}
            className="h-7 w-32 text-xs"
            aria-label={`${t("modelGateway:accounts.fields.maxConcurrency")} ${idx + 1}`}
            placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
            value={acc.maxConcurrency}
            onChange={(e) => actionsRef.current.onDraftConcChange(acc.tempId, e.target.value)}
          />
          <Input
            type="number"
            min={0}
            max={MAX_ACCOUNT_RPM}
            className="h-7 w-32 text-xs"
            aria-label={`${t("modelGateway:accounts.fields.maxRpm")} ${idx + 1}`}
            placeholder={t("modelGateway:accounts.fields.maxRpm")}
            value={acc.maxRpm}
            onChange={(e) => actionsRef.current.onDraftRpmChange(acc.tempId, e.target.value)}
          />
        </div>
      ) : null}
    </div>
  );
});

type DraftAccountsListProps = {
  draftAccounts: readonly ProviderDraftAccount[];
  allowRemoveLast: boolean;
  showCreateLimits: boolean;
  actionsRef: RefObject<DraftRowActions>;
};

const DraftAccountsList = memo(function DraftAccountsList({
  draftAccounts,
  allowRemoveLast,
  showCreateLimits,
  actionsRef,
}: DraftAccountsListProps) {
  const rowHeight = showCreateLimits ? DRAFT_LIMITS_ROW_HEIGHT : ACCOUNT_ROW_HEIGHT;
  const {
    range,
    ref: scroller,
    enabled: virtualEnabled,
  } = useRowWindow<HTMLDivElement>(
    draftAccounts.length,
    rowHeight,
    ACCOUNTS_VIEWPORT_HEIGHT,
    ACCOUNTS_VIRTUAL_THRESHOLD,
  );
  const canRemove = allowRemoveLast || draftAccounts.length > 1;

  if (draftAccounts.length === 0) return null;

  if (!virtualEnabled) {
    return (
      <div className="divide-y">
        {draftAccounts.map((acc, idx) => (
          <DraftAccountRow
            key={acc.tempId}
            acc={acc}
            idx={idx}
            canRemove={canRemove}
            showCreateLimits={showCreateLimits}
            bordered={false}
            actionsRef={actionsRef}
          />
        ))}
      </div>
    );
  }

  return (
    <div ref={scroller} data-testid="draft-accounts-scroller" className="max-h-96 overflow-y-auto">
      <div style={{ paddingTop: range.topSpacer, paddingBottom: range.bottomSpacer }}>
        {draftAccounts.slice(range.startIndex, range.endIndex).map((acc, offset) => (
          <DraftAccountRow
            key={acc.tempId}
            acc={acc}
            idx={range.startIndex + offset}
            canRemove={canRemove}
            showCreateLimits={showCreateLimits}
            bordered
            actionsRef={actionsRef}
          />
        ))}
      </div>
    </div>
  );
});

export function ProviderAccountsSection({
  editing,
  savePending,
  accounts,
  rebind,
  isSubscriptionProvider = false,
  onStartDeviceSignIn,
  onRefreshUsage,
  refreshingAccountId,
}: ProviderAccountsSectionProps) {
  const {
    existingAccounts,
    rotatingAccountId,
    rotateKeyValue,
    rotatePending,
    onToggleAccountStatus,
    onToggleRotate,
    onRotateKeyValueChange,
    onSaveRotateKey,
    onCancelRotate,
    editingLimitsId,
    editLabelValue,
    editConcValue,
    editRpmValue,
    saveLimitsPending,
    onToggleEditLimits,
    onEditLabelValueChange,
    onEditConcValueChange,
    onEditRpmValueChange,
    onSaveLimits,
    onRequestDeleteAccount,
    addingAccount,
    onStartAddAccount,
    newAccLabel,
    newAccKey,
    newAccConc,
    newAccRpm,
    addAccountPending,
    onNewAccLabelChange,
    onNewAccKeyChange,
    onNewAccConcChange,
    onNewAccRpmChange,
    onCancelAddAccount,
    onSubmitAddAccount,
    draftAccounts,
    showCreateLimits,
    onToggleCreateLimits,
    onDraftLabelChange,
    onDraftKeyChange,
    onDraftConcChange,
    onDraftRpmChange,
    onRemoveDraftAccount,
    onAddDraftAccount,
  } = accounts;
  const { t } = useTranslation(["modelGateway", "common"]);
  const isRebindActive = editing && !isSubscriptionProvider && Boolean(rebind?.active);

  const existingActionsRef = useRef<ExistingRowActions>({
    onToggleAccountStatus,
    onToggleRotate,
    onRotateKeyValueChange,
    onSaveRotateKey,
    onCancelRotate,
    onToggleEditLimits,
    onEditLabelValueChange,
    onEditConcValueChange,
    onEditRpmValueChange,
    onSaveLimits,
    onRequestDeleteAccount,
    onStartDeviceSignIn,
    onRefreshUsage,
  });
  const rebindActionsRef = useRef<RebindRowActions>({
    onAccountKeyChange: (accountId, val) => rebind?.onAccountKeyChange(accountId, val),
    onRequestDeleteAccount,
  });
  const draftActionsRef = useRef<DraftRowActions>({
    onDraftLabelChange,
    onDraftKeyChange,
    onDraftConcChange,
    onDraftRpmChange,
    onRemove: isRebindActive && rebind ? rebind.onRemoveDraftRow : onRemoveDraftAccount,
  });

  useLayoutEffect(() => {
    existingActionsRef.current = {
      onToggleAccountStatus,
      onToggleRotate,
      onRotateKeyValueChange,
      onSaveRotateKey,
      onCancelRotate,
      onToggleEditLimits,
      onEditLabelValueChange,
      onEditConcValueChange,
      onEditRpmValueChange,
      onSaveLimits,
      onRequestDeleteAccount,
      onStartDeviceSignIn,
      onRefreshUsage,
    };
    rebindActionsRef.current = {
      onAccountKeyChange: (accountId, val) => rebind?.onAccountKeyChange(accountId, val),
      onRequestDeleteAccount,
    };
    draftActionsRef.current = {
      onDraftLabelChange,
      onDraftKeyChange,
      onDraftConcChange,
      onDraftRpmChange,
      onRemove: isRebindActive && rebind ? rebind.onRemoveDraftRow : onRemoveDraftAccount,
    };
  });

  return (
    <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
      <Label className="text-muted-foreground sm:pt-2">
        {t("modelGateway:providerEditor.accountsTitle")}
      </Label>
      <div className="flex flex-col gap-1.5">
        <div className="divide-y rounded-lg border bg-muted/15">
          {isRebindActive && rebind ? (
            <>
              <RebindAccountsList
                existingAccounts={existingAccounts}
                extraAccounts={rebind.extraAccounts}
                accountKeys={rebind.accountKeys}
                actionsRef={rebindActionsRef}
              />
              {rebind.showDraftRows ? (
                <DraftAccountsList
                  draftAccounts={draftAccounts}
                  allowRemoveLast={existingAccounts.length > 0 || rebind.extraAccounts.length > 0}
                  showCreateLimits={showCreateLimits}
                  actionsRef={draftActionsRef}
                />
              ) : null}
              <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
                <button
                  type="button"
                  disabled={savePending}
                  className="inline-flex items-center gap-2 text-xs text-muted-foreground transition-colors hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
                  onClick={rebind.onAddDraftRow}
                >
                  <PlusIcon className="size-3.5" />
                  <span>{t("modelGateway:providerEditor.addAnotherKey")}</span>
                </button>
              </div>
            </>
          ) : editing ? (
            <>
              <ExistingAccountsList
                existingAccounts={existingAccounts}
                isSubscriptionProvider={isSubscriptionProvider}
                canRefreshUsage={Boolean(onRefreshUsage)}
                canStartDeviceSignIn={Boolean(onStartDeviceSignIn)}
                refreshingAccountId={refreshingAccountId}
                rotatingAccountId={rotatingAccountId}
                rotateKeyValue={rotateKeyValue}
                rotatePending={rotatePending}
                editingLimitsId={editingLimitsId}
                editLabelValue={editLabelValue}
                editConcValue={editConcValue}
                editRpmValue={editRpmValue}
                saveLimitsPending={saveLimitsPending}
                actionsRef={existingActionsRef}
              />

              {isSubscriptionProvider ? (
                <button
                  type="button"
                  disabled={savePending}
                  className="flex w-full items-center gap-2 px-3 py-2.5 text-xs text-primary transition-colors hover:bg-muted/40 disabled:pointer-events-none disabled:opacity-50"
                  onClick={() => onStartDeviceSignIn?.()}
                >
                  <LogInIcon className="size-3.5" />
                  <span>{t("modelGateway:accounts.deviceSignIn")}</span>
                </button>
              ) : addingAccount ? (
                <div className="flex flex-col gap-2 px-3 py-2.5">
                  <div className="flex flex-wrap gap-2">
                    <Input
                      className="h-8 w-36 text-xs"
                      placeholder={t("modelGateway:providerEditor.keyLabelPlaceholder")}
                      value={newAccLabel}
                      onChange={(e) => onNewAccLabelChange(e.target.value)}
                    />
                    <Input
                      type="password"
                      autoComplete="off"
                      className="h-8 min-w-48 flex-1 font-mono text-xs"
                      placeholder={t("modelGateway:providerEditor.keyInputPlaceholder")}
                      value={newAccKey}
                      onChange={(e) => onNewAccKeyChange(e.target.value)}
                      onPaste={(e) => {
                        const pasted = e.clipboardData.getData("text");
                        if (!/[\r\n]/.test(pasted)) return;
                        e.preventDefault();
                        const start = e.currentTarget.selectionStart ?? newAccKey.length;
                        const end = e.currentTarget.selectionEnd ?? newAccKey.length;
                        const combined = newAccKey.slice(0, start) + pasted + newAccKey.slice(end);
                        onNewAccKeyChange(parseBulkApiKeys(combined).join(","));
                      }}
                    />
                  </div>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <Input
                        type="number"
                        min={0}
                        max={1000}
                        className="h-7 w-28 text-xs"
                        placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
                        value={newAccConc}
                        onChange={(e) => onNewAccConcChange(e.target.value)}
                      />
                      <Input
                        type="number"
                        min={0}
                        max={10000}
                        className="h-7 w-28 text-xs"
                        placeholder={t("modelGateway:accounts.fields.maxRpm")}
                        value={newAccRpm}
                        onChange={(e) => onNewAccRpmChange(e.target.value)}
                      />
                    </div>
                    <div className="flex items-center gap-1.5">
                      <Button
                        type="button"
                        size="sm"
                        variant="ghost"
                        disabled={addAccountPending || savePending}
                        onClick={onCancelAddAccount}
                      >
                        {t("common:actions.cancel")}
                      </Button>
                      <Button
                        type="button"
                        size="sm"
                        disabled={!newAccKey.trim() || addAccountPending || savePending}
                        onClick={() => onSubmitAddAccount(savePending)}
                      >
                        {addAccountPending ? <Spinner data-icon="inline-start" /> : null}
                        {t("modelGateway:providerEditor.add")}
                      </Button>
                    </div>
                  </div>
                </div>
              ) : (
                <button
                  type="button"
                  disabled={savePending}
                  className="flex w-full items-center gap-2 px-3 py-2.5 text-xs text-muted-foreground transition-colors hover:bg-muted/40 hover:text-foreground disabled:pointer-events-none disabled:opacity-50"
                  onClick={onStartAddAccount}
                >
                  <PlusIcon className="size-3.5" />
                  <span>{t("modelGateway:providerEditor.addAnotherKey")}</span>
                </button>
              )}
            </>
          ) : isSubscriptionProvider ? (
            <div className="px-3 py-3 text-xs text-muted-foreground">
              {t("modelGateway:providerEditor.subscriptionSaveFirstHint")}
            </div>
          ) : (
            <>
              <DraftAccountsList
                draftAccounts={draftAccounts}
                allowRemoveLast={false}
                showCreateLimits={showCreateLimits}
                actionsRef={draftActionsRef}
              />
              <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
                <button
                  type="button"
                  className="inline-flex items-center gap-2 text-xs text-muted-foreground transition-colors hover:text-foreground"
                  onClick={onAddDraftAccount}
                >
                  <PlusIcon className="size-3.5" />
                  <span>{t("modelGateway:providerEditor.addAnotherKey")}</span>
                </button>
                <button
                  type="button"
                  className="text-xs text-muted-foreground transition-colors hover:text-foreground"
                  onClick={onToggleCreateLimits}
                >
                  {showCreateLimits
                    ? t("modelGateway:providerEditor.hideDraftLimits")
                    : t("modelGateway:providerEditor.showDraftLimits")}
                </button>
              </div>
            </>
          )}
        </div>
        <p className="text-xs text-muted-foreground">
          {isRebindActive
            ? t("modelGateway:providerEditor.rebindInlineNote")
            : t("modelGateway:providerEditor.keyWriteOnlyNote")}
        </p>
      </div>
    </div>
  );
}
