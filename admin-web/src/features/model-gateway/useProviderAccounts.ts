import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { toast } from "~/components/ui/toast";
import {
  allGatewayAccountsQuery,
  API_KEY_RE,
  type GatewayAccount,
  type GatewayProvider,
  MAX_ACCOUNT_CONCURRENCY,
  MAX_ACCOUNT_RPM,
  modelGatewayKeys,
} from "~/features/model-gateway/api";
import { gatewayErrorMessage } from "~/features/model-gateway/errors";
import { parseBulkApiKeys } from "~/features/model-gateway/modelFamilies";
import { useApiMutation } from "~/hooks/useApiMutation";

export type ProviderDraftAccount = {
  tempId: string;
  label: string;
  apiKey: string;
  maxConcurrency: string;
  maxRpm: string;
};

const MAX_BULK_KEYS = 50;

type PendingKeyAttempt = {
  idempotencyKey: string;
  label: string;
  labelInput: string;
  conc?: number;
  rpm?: number;
};

async function runBulkAccountCreates(opts: {
  tenant: string;
  providerId: string;
  keys: string[];
  batchAttempts: Map<string, PendingKeyAttempt>;
  pendingKeyAttempts: Map<string, PendingKeyAttempt>;
  batchPrefixedKeys: Set<string>;
  knownOccupiedLabels: Set<string>;
  setNewAccKey: (val: string) => void;
  invalidateAccounts: () => void;
}) {
  let created = 0;
  let labelConflict = false;
  try {
    for (const [idx, key] of opts.keys.entries()) {
      const attempt = opts.batchAttempts.get(key)!;
      try {
        await api.modelGateway.createAccount({
          path: { provider: opts.providerId },
          headers: { "X-OpenGent-Tenant": opts.tenant, "Idempotency-Key": attempt.idempotencyKey },
          body: {
            auth_kind: "api_key",
            account_label: attempt.label,
            api_key: key,
            status: "active",
            limits:
              attempt.conc !== undefined || attempt.rpm !== undefined
                ? { max_concurrency: attempt.conc, max_rpm: attempt.rpm }
                : undefined,
          },
        });
      } catch (err) {
        const details =
          typeof err === "object" && err !== null && "details" in err
            ? (err as { details?: Record<string, unknown> }).details
            : undefined;
        const isLabelConflict =
          typeof err === "object" &&
          err !== null &&
          (("code" in err && (err as { code?: unknown }).code === "CONFLICT") ||
            ("status" in err && (err as { status?: unknown }).status === 409)) &&
          details?.field === "account_label";
        if (isLabelConflict) {
          // Release only on account_label 409; keep Idempotency-Key on pending 409 so retries replay instead of duplicating.
          opts.knownOccupiedLabels.add(attempt.label.trim().toLowerCase());
          opts.pendingKeyAttempts.delete(key);
          labelConflict = true;
        }
        throw err;
      }
      opts.pendingKeyAttempts.delete(key);
      opts.batchPrefixedKeys.delete(key);
      created += 1;
      // Remove committed key immediately; join remaining keys with "," because <input type="password"> strips newlines.
      opts.setNewAccKey(opts.keys.slice(idx + 1).join(","));
    }
  } finally {
    if (created > 0 || labelConflict) {
      opts.invalidateAccounts();
    }
  }
}

type UseProviderAccountsOptions = {
  tenant: string;
  initial: GatewayProvider | null;
  editing: boolean;
  onBindDraftKeyDestinations: () => void;
  onAllDraftKeysCleared: () => void;
};

export function useProviderAccounts({
  tenant,
  initial,
  editing,
  onBindDraftKeyDestinations,
  onAllDraftKeysCleared,
}: UseProviderAccountsOptions) {
  const { t } = useTranslation(["modelGateway", "common"]);
  const queryClient = useQueryClient();

  const [draftAccounts, setDraftAccounts] = useState<ProviderDraftAccount[]>([
    { tempId: "k1", label: "Key 1", apiKey: "", maxConcurrency: "", maxRpm: "" },
  ]);
  const [showCreateLimits, setShowCreateLimits] = useState(false);

  const accountsQuery = useQuery({
    ...allGatewayAccountsQuery(tenant, initial?.id ?? ""),
    enabled: editing,
  });

  const pendingKeyAttemptsRef = useRef<
    Map<
      string,
      { idempotencyKey: string; label: string; labelInput: string; conc?: number; rpm?: number }
    >
  >(new Map());
  // Keep numbered label allocation when a multi-key batch retries down to its last remaining key.
  const batchPrefixedKeysRef = useRef<Set<string>>(new Set());
  const knownOccupiedLabelsRef = useRef<Set<string>>(new Set());

  const [addingAccount, setAddingAccount] = useState(false);
  const [newAccLabel, setNewAccLabel] = useState("");
  const [newAccKey, setNewAccKey] = useState("");
  const [newAccConc, setNewAccConc] = useState("");
  const [newAccRpm, setNewAccRpm] = useState("");
  const [rotatingAccountId, setRotatingAccountId] = useState<string | null>(null);
  const [rotateKeyValue, setRotateKeyValue] = useState("");
  const [editingLimitsId, setEditingLimitsId] = useState<string | null>(null);
  const [editLabelValue, setEditLabelValue] = useState("");
  const [editConcValue, setEditConcValue] = useState("");
  const [editRpmValue, setEditRpmValue] = useState("");
  const [deletingAccount, setDeletingAccount] = useState<GatewayAccount | null>(null);
  const [deleteAccountError, setDeleteAccountError] = useState<unknown>(null);

  const clearDraftKeysUi = () => {
    setDraftAccounts((prev) => prev.map((a) => (a.apiKey ? { ...a, apiKey: "" } : a)));
    toast.add({
      type: "info",
      title: t("modelGateway:providerPresets.keysCleared"),
    });
  };

  const addExistingAccount = useApiMutation({
    mutationFn: async () => {
      if (!initial) return;
      const keys = parseBulkApiKeys(newAccKey);
      if (keys.length === 0) throw new Error(t("modelGateway:validation.apiKey"));
      if (keys.length > MAX_BULK_KEYS) {
        throw new Error(t("modelGateway:providerEditor.maxBulkKeys", { max: MAX_BULK_KEYS }));
      }
      for (const key of keys) {
        if (!API_KEY_RE.test(key)) throw new Error(t("modelGateway:validation.apiKeyFormat"));
      }
      const conc = newAccConc.trim() === "" ? undefined : Number.parseInt(newAccConc, 10);
      if (
        conc !== undefined &&
        (!Number.isInteger(conc) || conc < 0 || conc > MAX_ACCOUNT_CONCURRENCY)
      ) {
        throw new Error(t("modelGateway:validation.maxConcurrency"));
      }
      const rpm = newAccRpm.trim() === "" ? undefined : Number.parseInt(newAccRpm, 10);
      if (rpm !== undefined && (!Number.isInteger(rpm) || rpm < 0 || rpm > MAX_ACCOUNT_RPM)) {
        throw new Error(t("modelGateway:validation.maxRpm"));
      }
      const existingCount = accountsQuery.data?.length ?? 0;
      const trimmedLabelInput = newAccLabel.trim();
      const keySet = new Set(keys);
      for (const k of pendingKeyAttemptsRef.current.keys()) {
        if (!keySet.has(k)) pendingKeyAttemptsRef.current.delete(k);
      }
      for (const k of batchPrefixedKeysRef.current) {
        if (!keySet.has(k)) batchPrefixedKeysRef.current.delete(k);
      }
      if (keys.length > 1) {
        for (const k of keys) batchPrefixedKeysRef.current.add(k);
      }
      // Pre-lock batch labels and Idempotency-Keys before the first write so retries never collide or duplicate.
      const reservedLabels = new Set<string>(knownOccupiedLabelsRef.current);
      for (const a of accountsQuery.data ?? []) {
        const norm = a.account_label.trim().toLowerCase();
        if (norm) reservedLabels.add(norm);
      }
      for (const k of keys) {
        const existing = pendingKeyAttemptsRef.current.get(k);
        if (
          existing &&
          existing.labelInput === trimmedLabelInput &&
          existing.conc === conc &&
          existing.rpm === rpm
        ) {
          reservedLabels.add(existing.label.trim().toLowerCase());
        }
      }
      let nextSeq = existingCount + 1;
      for (const k of keys) {
        const existing = pendingKeyAttemptsRef.current.get(k);
        if (
          existing &&
          existing.labelInput === trimmedLabelInput &&
          existing.conc === conc &&
          existing.rpm === rpm
        ) {
          continue;
        }
        const fromBatch = keys.length > 1 || batchPrefixedKeysRef.current.has(k);
        let label: string;
        if (!fromBatch && trimmedLabelInput) {
          label = trimmedLabelInput;
        } else {
          do {
            label = `${trimmedLabelInput || "Key"} ${nextSeq}`;
            nextSeq += 1;
          } while (reservedLabels.has(label.toLowerCase()));
        }
        reservedLabels.add(label.toLowerCase());
        const idempotencyKey =
          typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
            ? crypto.randomUUID()
            : `acc-${Date.now()}-${Math.random().toString(36).slice(2)}`;
        pendingKeyAttemptsRef.current.set(k, {
          idempotencyKey,
          label,
          labelInput: trimmedLabelInput,
          conc,
          rpm,
        });
      }
      const batchAttempts = new Map(pendingKeyAttemptsRef.current);
      await runBulkAccountCreates({
        tenant,
        providerId: initial.id,
        keys,
        batchAttempts,
        pendingKeyAttempts: pendingKeyAttemptsRef.current,
        batchPrefixedKeys: batchPrefixedKeysRef.current,
        knownOccupiedLabels: knownOccupiedLabelsRef.current,
        setNewAccKey,
        invalidateAccounts: () => {
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.accounts(tenant, initial.id),
          });
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.routeGroups(tenant),
          });
          void queryClient.invalidateQueries({
            queryKey: modelGatewayKeys.globalHealth(tenant),
          });
        },
      });
      return keys.length;
    },
    invalidate: initial
      ? [
          modelGatewayKeys.accounts(tenant, initial.id),
          modelGatewayKeys.routeGroups(tenant),
          modelGatewayKeys.globalHealth(tenant),
        ]
      : [],
    success: (count) =>
      count && count > 1
        ? t("modelGateway:providerEditor.bulkKeysAdded", { count })
        : t("modelGateway:accounts.updated"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => {
      pendingKeyAttemptsRef.current.clear();
      batchPrefixedKeysRef.current.clear();
      knownOccupiedLabelsRef.current.clear();
      setNewAccLabel("");
      setNewAccKey("");
      setNewAccConc("");
      setNewAccRpm("");
      setAddingAccount(false);
    },
  });

  const toggleAccountStatus = useApiMutation({
    mutationFn: (acc: GatewayAccount) =>
      api.modelGateway.updateAccount({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: initial!.id, account: acc.id },
        body: { status: acc.status === "active" ? "disabled" : "active" },
      }),
    invalidate: initial
      ? [
          modelGatewayKeys.accounts(tenant, initial.id),
          modelGatewayKeys.routeGroups(tenant),
          modelGatewayKeys.globalHealth(tenant),
        ]
      : [],
    error: (err) => gatewayErrorMessage(err, "accountSave"),
  });

  const rotateAccountKey = useApiMutation({
    mutationFn: ({ accountId, apiKey }: { accountId: string; apiKey: string }) =>
      api.modelGateway.updateAccount({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: initial!.id, account: accountId },
        body: { api_key: apiKey },
      }),
    invalidate: initial
      ? [
          modelGatewayKeys.accounts(tenant, initial.id),
          modelGatewayKeys.routeGroups(tenant),
          modelGatewayKeys.globalHealth(tenant),
        ]
      : [],
    success: t("modelGateway:accounts.updated"),
    error: (err) => gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => {
      setRotatingAccountId(null);
      setRotateKeyValue("");
    },
  });

  const saveAccountLimits = useApiMutation({
    mutationFn: ({
      accountId,
      label,
      conc,
      rpm,
    }: {
      accountId: string;
      label: string;
      conc: string;
      rpm: string;
    }) => {
      const trimmedLabel = label.trim();
      if (!trimmedLabel || trimmedLabel.length > 100) {
        throw new Error(t("modelGateway:validation.accountLabel"));
      }
      const limits: { max_concurrency?: number; max_rpm?: number } = {};
      if (conc.trim() !== "") {
        const parsed = Number(conc.trim());
        if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_CONCURRENCY) {
          throw new Error(
            t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_CONCURRENCY }),
          );
        }
        limits.max_concurrency = parsed;
      }
      if (rpm.trim() !== "") {
        const parsed = Number(rpm.trim());
        if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_RPM) {
          throw new Error(t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_RPM }));
        }
        limits.max_rpm = parsed;
      }
      return api.modelGateway.updateAccount({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: initial!.id, account: accountId },
        body: { account_label: trimmedLabel, limits },
      });
    },
    invalidate: initial ? [modelGatewayKeys.accounts(tenant, initial.id)] : [],
    success: t("modelGateway:accounts.updated"),
    error: (err) =>
      err instanceof Error && !("code" in err)
        ? err.message
        : gatewayErrorMessage(err, "accountSave"),
    onSuccess: () => setEditingLimitsId(null),
  });

  const deleteAccountMutation = useApiMutation({
    mutationFn: (accountId: string) =>
      api.modelGateway.deleteAccount({
        headers: { "X-OpenGent-Tenant": tenant },
        path: { provider: initial!.id, account: accountId },
      }),
    invalidate: initial
      ? [
          modelGatewayKeys.accounts(tenant, initial.id),
          modelGatewayKeys.routeGroups(tenant),
          modelGatewayKeys.globalHealth(tenant),
        ]
      : [],
    success: t("modelGateway:accounts.deleted"),
    toastError: false,
  });

  const handleDraftKeyChange = (tempId: string, raw: string) => {
    const keys = parseBulkApiKeys(raw);
    if (keys.length > 1) {
      onBindDraftKeyDestinations();
      setDraftAccounts((prev) => {
        const idx = prev.findIndex((a) => a.tempId === tempId);
        if (idx < 0) return prev;
        const orig = prev[idx]!;
        const usedLabels = new Set(prev.map((a) => a.label.trim().toLowerCase()).filter(Boolean));
        let nextSeq = prev.length + 1;
        const nextFreeLabel = () => {
          let candidate: string;
          do {
            candidate = `Key ${nextSeq}`;
            nextSeq += 1;
          } while (usedLabels.has(candidate.toLowerCase()));
          usedLabels.add(candidate.toLowerCase());
          return candidate;
        };
        const expanded: ProviderDraftAccount[] = keys.map((k, kIdx) => ({
          tempId: kIdx === 0 ? tempId : `k_${Date.now()}_${kIdx}`,
          label: kIdx === 0 ? orig.label : nextFreeLabel(),
          apiKey: k,
          maxConcurrency: kIdx === 0 ? orig.maxConcurrency : "",
          maxRpm: kIdx === 0 ? orig.maxRpm : "",
        }));
        return [...prev.slice(0, idx), ...expanded, ...prev.slice(idx + 1)];
      });
      toast.add({
        type: "success",
        title: t("modelGateway:providerEditor.bulkKeysAdded", { count: keys.length }),
      });
      return;
    }
    const nextAccounts = draftAccounts.map((a) =>
      a.tempId === tempId ? { ...a, apiKey: raw } : a,
    );
    if (raw.trim() !== "") {
      onBindDraftKeyDestinations();
    } else if (!nextAccounts.some((a) => a.apiKey.trim() !== "")) {
      onAllDraftKeysCleared();
    }
    setDraftAccounts(nextAccounts);
  };

  const buildCreateAccountsPayload = () =>
    draftAccounts
      .filter((a) => a.apiKey.trim() !== "")
      .map((a, idx) => {
        const key = a.apiKey.trim();
        if (!API_KEY_RE.test(key)) throw new Error(t("modelGateway:validation.apiKeyFormat"));
        let conc: number | undefined;
        if (a.maxConcurrency.trim() !== "") {
          const parsed = Number(a.maxConcurrency.trim());
          if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_CONCURRENCY) {
            throw new Error(
              t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_CONCURRENCY }),
            );
          }
          conc = parsed;
        }
        let rpm: number | undefined;
        if (a.maxRpm.trim() !== "") {
          const parsed = Number(a.maxRpm.trim());
          if (!Number.isInteger(parsed) || parsed < 0 || parsed > MAX_ACCOUNT_RPM) {
            throw new Error(t("modelGateway:validation.limitRange", { max: MAX_ACCOUNT_RPM }));
          }
          rpm = parsed;
        }
        return {
          auth_kind: "api_key" as const,
          account_label: a.label.trim() || `Key ${idx + 1}`,
          api_key: key,
          status: "active" as const,
          limits:
            conc !== undefined || rpm !== undefined
              ? { max_concurrency: conc, max_rpm: rpm }
              : undefined,
        };
      });

  const existingAccounts = accountsQuery.data ?? [];
  const firstDraftKey = draftAccounts.map((a) => a.apiKey.trim()).find(Boolean) ?? "";
  const hasDraftKey = firstDraftKey !== "";

  return {
    existingAccounts,
    draftAccounts,
    firstDraftKey,
    hasDraftKey,
    clearDraftKeysUi,
    buildCreateAccountsPayload,
    addAccountPending: addExistingAccount.isPending,
    rotatingAccountId,
    rotateKeyValue,
    rotatePending: rotateAccountKey.isPending,
    onToggleAccountStatus: (acc: GatewayAccount) => toggleAccountStatus.mutate(acc),
    onToggleRotate: (acc: GatewayAccount) => {
      setRotatingAccountId(rotatingAccountId === acc.id ? null : acc.id);
      setRotateKeyValue("");
    },
    onRotateKeyValueChange: setRotateKeyValue,
    onSaveRotateKey: (accountId: string, apiKey: string) =>
      rotateAccountKey.mutate({ accountId, apiKey }),
    onCancelRotate: () => setRotatingAccountId(null),
    editingLimitsId,
    editLabelValue,
    editConcValue,
    editRpmValue,
    saveLimitsPending: saveAccountLimits.isPending,
    onToggleEditLimits: (acc: GatewayAccount) => {
      if (editingLimitsId === acc.id) {
        setEditingLimitsId(null);
      } else {
        setEditingLimitsId(acc.id);
        setEditLabelValue(acc.account_label);
        setEditConcValue(
          acc.limits.max_concurrency != null ? String(acc.limits.max_concurrency) : "",
        );
        setEditRpmValue(acc.limits.max_rpm != null ? String(acc.limits.max_rpm) : "");
      }
    },
    onEditLabelValueChange: setEditLabelValue,
    onEditConcValueChange: setEditConcValue,
    onEditRpmValueChange: setEditRpmValue,
    onSaveLimits: (v: { accountId: string; label: string; conc: string; rpm: string }) =>
      saveAccountLimits.mutate(v),
    deletingAccount,
    deleteAccountError,
    onRequestDeleteAccount: (acc: GatewayAccount) => {
      setDeleteAccountError(null);
      setDeletingAccount(acc);
    },
    onDismissDeleteAccount: () => {
      setDeletingAccount(null);
      setDeleteAccountError(null);
    },
    onConfirmDeleteAccount: () => {
      if (!deletingAccount) return Promise.resolve();
      setDeleteAccountError(null);
      return deleteAccountMutation.mutateAsync(deletingAccount.id).then(
        () => {
          setDeletingAccount(null);
        },
        (err) => {
          setDeleteAccountError(err);
          throw err;
        },
      );
    },
    addingAccount,
    onStartAddAccount: () => setAddingAccount(true),
    newAccLabel,
    newAccKey,
    newAccConc,
    newAccRpm,
    onNewAccLabelChange: setNewAccLabel,
    onNewAccKeyChange: setNewAccKey,
    onNewAccConcChange: setNewAccConc,
    onNewAccRpmChange: setNewAccRpm,
    onCancelAddAccount: () => {
      pendingKeyAttemptsRef.current.clear();
      batchPrefixedKeysRef.current.clear();
      knownOccupiedLabelsRef.current.clear();
      setNewAccLabel("");
      setNewAccKey("");
      setNewAccConc("");
      setNewAccRpm("");
      setAddingAccount(false);
    },
    onSubmitAddAccount: (savePending: boolean) => {
      if (savePending || addExistingAccount.isPending) return;
      addExistingAccount.mutate();
    },
    showCreateLimits,
    onToggleCreateLimits: () => setShowCreateLimits((v) => !v),
    onDraftLabelChange: (tempId: string, val: string) =>
      setDraftAccounts((prev) => prev.map((a) => (a.tempId === tempId ? { ...a, label: val } : a))),
    onDraftKeyChange: handleDraftKeyChange,
    onDraftConcChange: (tempId: string, val: string) =>
      setDraftAccounts((prev) =>
        prev.map((a) => (a.tempId === tempId ? { ...a, maxConcurrency: val } : a)),
      ),
    onDraftRpmChange: (tempId: string, val: string) =>
      setDraftAccounts((prev) =>
        prev.map((a) => (a.tempId === tempId ? { ...a, maxRpm: val } : a)),
      ),
    onRemoveDraftAccount: (tempId: string) =>
      setDraftAccounts((prev) => prev.filter((a) => a.tempId !== tempId)),
    onAddDraftAccount: () =>
      setDraftAccounts((prev) => {
        const used = new Set(prev.map((a) => a.label.trim().toLowerCase()).filter(Boolean));
        let seq = prev.length + 1;
        let label = `Key ${seq}`;
        while (used.has(label.toLowerCase())) {
          seq += 1;
          label = `Key ${seq}`;
        }
        return [
          ...prev,
          {
            tempId: `k_${Date.now()}`,
            label,
            apiKey: "",
            maxConcurrency: "",
            maxRpm: "",
          },
        ];
      }),
  };
}

export type ProviderAccountsController = ReturnType<typeof useProviderAccounts>;
