import {
  CheckCircle2Icon,
  CircleIcon,
  KeyRoundIcon,
  PencilIcon,
  PlusIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react";
import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Input } from "~/components/ui/input";
import { Label } from "~/components/ui/label";
import { Spinner } from "~/components/ui/spinner";
import {
  type GatewayAccount,
  MAX_ACCOUNT_CONCURRENCY,
  MAX_ACCOUNT_RPM,
} from "~/features/model-gateway/api";
import { parseBulkApiKeys } from "~/features/model-gateway/modelFamilies";

export type ProviderDraftAccount = {
  tempId: string;
  label: string;
  apiKey: string;
  maxConcurrency: string;
  maxRpm: string;
};

type ProviderAccountsSectionProps = {
  editing: boolean;
  savePending: boolean;
  existingAccounts: GatewayAccount[];
  rotatingAccountId: string | null;
  rotateKeyValue: string;
  rotatePending: boolean;
  onToggleAccountStatus: (acc: GatewayAccount) => void;
  onToggleRotate: (acc: GatewayAccount) => void;
  onRotateKeyValueChange: (val: string) => void;
  onSaveRotateKey: (accountId: string, apiKey: string) => void;
  onCancelRotate: () => void;
  editingLimitsId: string | null;
  editLabelValue: string;
  editConcValue: string;
  editRpmValue: string;
  saveLimitsPending: boolean;
  onToggleEditLimits: (acc: GatewayAccount) => void;
  onEditLabelValueChange: (val: string) => void;
  onEditConcValueChange: (val: string) => void;
  onEditRpmValueChange: (val: string) => void;
  onSaveLimits: (v: { accountId: string; label: string; conc: string; rpm: string }) => void;
  onRequestDeleteAccount: (acc: GatewayAccount) => void;
  addingAccount: boolean;
  onStartAddAccount: () => void;
  newAccLabel: string;
  newAccKey: string;
  newAccConc: string;
  newAccRpm: string;
  addAccountPending: boolean;
  onNewAccLabelChange: (val: string) => void;
  onNewAccKeyChange: (val: string) => void;
  onNewAccConcChange: (val: string) => void;
  onNewAccRpmChange: (val: string) => void;
  onCancelAddAccount: () => void;
  onSubmitAddAccount: () => void;
  draftAccounts: ProviderDraftAccount[];
  showCreateLimits: boolean;
  onToggleCreateLimits: () => void;
  onDraftLabelChange: (tempId: string, val: string) => void;
  onDraftKeyChange: (tempId: string, val: string) => void;
  onDraftConcChange: (tempId: string, val: string) => void;
  onDraftRpmChange: (tempId: string, val: string) => void;
  onRemoveDraftAccount: (tempId: string) => void;
  onAddDraftAccount: () => void;
};

export function ProviderAccountsSection({
  editing,
  savePending,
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
}: ProviderAccountsSectionProps) {
  const { t } = useTranslation(["modelGateway", "common"]);
  return (
    <div className="grid grid-cols-1 gap-2 sm:grid-cols-[96px_1fr] sm:items-start sm:gap-4">
      <Label className="text-muted-foreground sm:pt-2">
        {t("modelGateway:providerEditor.accountsTitle")}
      </Label>
      <div className="flex flex-col gap-1.5">
        <div className="divide-y rounded-lg border bg-muted/15">
          {editing ? (
            <>
              {existingAccounts.map((acc) => {
                const active = acc.status === "active";
                const hasLimits = acc.limits.max_concurrency != null || acc.limits.max_rpm != null;
                return (
                  <div key={acc.id} className="flex flex-col gap-2 px-3 py-2.5">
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
                          onClick={() => onToggleAccountStatus(acc)}
                        >
                          {active ? (
                            <CheckCircle2Icon className="size-4 text-success" />
                          ) : (
                            <CircleIcon className="size-4" />
                          )}
                        </button>
                        <span className="font-mono text-xs font-medium">
                          ••••{acc.credential_last4}
                        </span>
                        <span className="truncate text-xs text-muted-foreground">
                          {acc.account_label}
                        </span>
                        <button
                          type="button"
                          className="rounded px-1.5 py-0.5 text-xs text-muted-foreground hover:bg-muted hover:text-foreground"
                          onClick={() => onToggleEditLimits(acc)}
                        >
                          {hasLimits
                            ? t("modelGateway:accounts.limitsSummary", {
                                concurrency:
                                  acc.limits.max_concurrency === 0
                                    ? t("modelGateway:accounts.limitUnlimited")
                                    : (acc.limits.max_concurrency ??
                                      t("modelGateway:accounts.limitDefault")),
                                rpm:
                                  acc.limits.max_rpm === 0
                                    ? t("modelGateway:accounts.limitUnlimited")
                                    : (acc.limits.max_rpm ??
                                      t("modelGateway:accounts.limitDefault")),
                              })
                            : t("modelGateway:providerEditor.limitsUnlimited")}
                        </button>
                      </div>
                      <div className="flex items-center gap-1">
                        <Badge variant={active ? "secondary" : "outline"} className="text-[11px]">
                          {active
                            ? t("modelGateway:providerEditor.accountActive")
                            : t("modelGateway:providerEditor.accountDisabled")}
                        </Badge>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("modelGateway:accounts.rotate")}
                          onClick={() => onToggleRotate(acc)}
                        >
                          <PencilIcon className="size-3.5" />
                        </Button>
                        <Button
                          type="button"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={t("common:actions.delete")}
                          onClick={() => onRequestDeleteAccount(acc)}
                        >
                          <Trash2Icon className="size-3.5 text-muted-foreground hover:text-destructive" />
                        </Button>
                      </div>
                    </div>

                    {rotatingAccountId === acc.id ? (
                      <div className="flex items-center gap-2 pl-6">
                        <Input
                          type="password"
                          autoComplete="off"
                          className="h-8 flex-1 font-mono text-xs"
                          placeholder={t("modelGateway:currentKey", {
                            last4: acc.credential_last4,
                          })}
                          value={rotateKeyValue}
                          onChange={(e) => onRotateKeyValueChange(e.target.value)}
                        />
                        <Button
                          type="button"
                          size="sm"
                          disabled={!rotateKeyValue.trim() || rotatePending}
                          onClick={() => onSaveRotateKey(acc.id, rotateKeyValue.trim())}
                        >
                          {t("common:actions.save")}
                        </Button>
                        <Button type="button" size="sm" variant="ghost" onClick={onCancelRotate}>
                          <XIcon className="size-3.5" />
                        </Button>
                      </div>
                    ) : null}

                    {editingLimitsId === acc.id ? (
                      <div className="flex flex-wrap items-center gap-2 pl-6">
                        <Input
                          className="h-8 w-36 text-xs"
                          aria-label={t("modelGateway:accounts.fields.label")}
                          placeholder={t("modelGateway:accounts.fields.label")}
                          value={editLabelValue}
                          onChange={(e) => onEditLabelValueChange(e.target.value)}
                        />
                        <Input
                          type="number"
                          min={0}
                          max={MAX_ACCOUNT_CONCURRENCY}
                          className="h-8 w-32 text-xs"
                          placeholder={t("modelGateway:accounts.fields.maxConcurrency")}
                          value={editConcValue}
                          onChange={(e) => onEditConcValueChange(e.target.value)}
                        />
                        <Input
                          type="number"
                          min={0}
                          max={MAX_ACCOUNT_RPM}
                          className="h-8 w-32 text-xs"
                          placeholder={t("modelGateway:accounts.fields.maxRpm")}
                          value={editRpmValue}
                          onChange={(e) => onEditRpmValueChange(e.target.value)}
                        />
                        <Button
                          type="button"
                          size="sm"
                          disabled={saveLimitsPending}
                          onClick={() =>
                            onSaveLimits({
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
              })}

              {addingAccount ? (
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
                        onClick={onSubmitAddAccount}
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
          ) : (
            <>
              {draftAccounts.map((acc, idx) => (
                <div key={acc.tempId} className="flex flex-col gap-1.5 px-3 py-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <KeyRoundIcon className="size-3.5 shrink-0 text-muted-foreground" />
                    <Input
                      className="h-8 w-28 text-xs"
                      aria-label={`${t("modelGateway:accounts.fields.label")} ${idx + 1}`}
                      placeholder={`Key ${idx + 1}`}
                      value={acc.label}
                      onChange={(e) => onDraftLabelChange(acc.tempId, e.target.value)}
                    />
                    <Input
                      type="password"
                      autoComplete="off"
                      className="h-8 min-w-44 flex-1 font-mono text-xs"
                      aria-label={`${t("modelGateway:accounts.fields.apiKey")} ${idx + 1}`}
                      placeholder={t("modelGateway:providerEditor.keyInputPlaceholder")}
                      value={acc.apiKey}
                      onChange={(e) => onDraftKeyChange(acc.tempId, e.target.value)}
                      onPaste={(e) => {
                        const pasted = e.clipboardData.getData("text");
                        if (!/[\r\n]/.test(pasted)) return;
                        e.preventDefault();
                        const start = e.currentTarget.selectionStart ?? acc.apiKey.length;
                        const end = e.currentTarget.selectionEnd ?? acc.apiKey.length;
                        const combined =
                          acc.apiKey.slice(0, start) + pasted + acc.apiKey.slice(end);
                        const parsed = parseBulkApiKeys(combined);
                        onDraftKeyChange(
                          acc.tempId,
                          parsed.length > 1 ? combined : (parsed[0] ?? ""),
                        );
                      }}
                    />
                    {draftAccounts.length > 1 ? (
                      <Button
                        type="button"
                        variant="ghost"
                        size="icon-sm"
                        aria-label={t("common:actions.delete")}
                        onClick={() => onRemoveDraftAccount(acc.tempId)}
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
                        onChange={(e) => onDraftConcChange(acc.tempId, e.target.value)}
                      />
                      <Input
                        type="number"
                        min={0}
                        max={MAX_ACCOUNT_RPM}
                        className="h-7 w-32 text-xs"
                        aria-label={`${t("modelGateway:accounts.fields.maxRpm")} ${idx + 1}`}
                        placeholder={t("modelGateway:accounts.fields.maxRpm")}
                        value={acc.maxRpm}
                        onChange={(e) => onDraftRpmChange(acc.tempId, e.target.value)}
                      />
                    </div>
                  ) : null}
                </div>
              ))}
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
          {t("modelGateway:providerEditor.keyWriteOnlyNote")}
        </p>
      </div>
    </div>
  );
}
