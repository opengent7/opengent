import { useState } from "react";

import type { GatewayProvider, ProviderAuthHeader } from "~/features/model-gateway/api";
import type { EffortRounding } from "~/features/model-gateway/components/EffortRoundingField";

type DuplicateAdvancedFields = {
  authHeader: ProviderAuthHeader;
  allowedProjectIds: string[];
  effortRounding: EffortRounding;
  priceRateInput?: string;
  countFree?: boolean;
  useFirst?: boolean;
  noStandIn?: boolean;
  modelSync?: boolean;
  autoDisableMissing?: boolean;
  disableOnEmptyList?: boolean;
  notifyEmail?: boolean;
};

type UseProviderAdvancedSettingsOptions = {
  initial: GatewayProvider | null;
  duplicateFrom?: DuplicateAdvancedFields | null;
};

export function useProviderAdvancedSettings({
  initial,
  duplicateFrom,
}: UseProviderAdvancedSettingsOptions) {
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [authHeader, setAuthHeader] = useState<ProviderAuthHeader>(
    duplicateFrom?.authHeader ?? initial?.auth_header ?? "",
  );
  const [allowedProjectIds, setAllowedProjectIds] = useState<string[]>(
    duplicateFrom?.allowedProjectIds ?? initial?.allowed_project_ids ?? [],
  );
  const [scopeValid, setScopeValid] = useState(true);
  const [effortRounding, setEffortRounding] = useState<EffortRounding>(
    duplicateFrom?.effortRounding ?? (initial?.effort_rounding as EffortRounding) ?? "inherit",
  );
  const [priceRateInput, setPriceRateInput] = useState(
    duplicateFrom?.priceRateInput ??
      (initial?.price_rate !== undefined ? String(initial.price_rate) : "1"),
  );
  const [countFree, setCountFree] = useState(
    duplicateFrom?.countFree ?? initial?.count_free ?? false,
  );
  const [useFirst, setUseFirst] = useState(duplicateFrom?.useFirst ?? initial?.use_first ?? false);
  const [noStandIn, setNoStandIn] = useState(
    duplicateFrom?.noStandIn ?? initial?.no_stand_in ?? false,
  );
  const [modelSync, setModelSync] = useState(
    duplicateFrom?.modelSync ?? initial?.model_sync === "on",
  );
  const [autoDisableMissing, setAutoDisableMissing] = useState(
    duplicateFrom?.autoDisableMissing ?? initial?.auto_disable_missing ?? false,
  );
  const [disableOnEmptyList, setDisableOnEmptyList] = useState(
    duplicateFrom?.disableOnEmptyList ?? initial?.disable_on_empty_list ?? false,
  );
  const [notifyEmail, setNotifyEmail] = useState(
    duplicateFrom?.notifyEmail ?? initial?.notify_email ?? false,
  );
  // 初始化后的快照：用于判断高级设置是否存在未保存修改。
  const [baseline] = useState(() => ({
    authHeader,
    allowedProjectIds: [...allowedProjectIds].sort().join("\n"),
    effortRounding,
    priceRateInput,
    countFree,
    useFirst,
    noStandIn,
    modelSync,
    autoDisableMissing,
    disableOnEmptyList,
    notifyEmail,
  }));
  const isDirty =
    authHeader !== baseline.authHeader ||
    [...allowedProjectIds].sort().join("\n") !== baseline.allowedProjectIds ||
    effortRounding !== baseline.effortRounding ||
    Number(priceRateInput.trim() || "1") !== Number(baseline.priceRateInput.trim() || "1") ||
    countFree !== baseline.countFree ||
    useFirst !== baseline.useFirst ||
    noStandIn !== baseline.noStandIn ||
    modelSync !== baseline.modelSync ||
    autoDisableMissing !== baseline.autoDisableMissing ||
    disableOnEmptyList !== baseline.disableOnEmptyList ||
    notifyEmail !== baseline.notifyEmail;

  return {
    isDirty,
    showAdvanced,
    onToggleAdvanced: () => setShowAdvanced((v) => !v),
    authHeader,
    setAuthHeader,
    onAuthHeaderChange: setAuthHeader,
    allowedProjectIds,
    onAllowedProjectIdsChange: setAllowedProjectIds,
    scopeValid,
    onScopeValidChange: setScopeValid,
    effortRounding,
    onEffortRoundingChange: setEffortRounding,
    priceRateInput,
    onPriceRateInputChange: setPriceRateInput,
    countFree,
    onCountFreeChange: setCountFree,
    useFirst,
    onUseFirstChange: setUseFirst,
    noStandIn,
    onNoStandInChange: setNoStandIn,
    modelSync,
    onModelSyncChange: setModelSync,
    autoDisableMissing,
    onAutoDisableMissingChange: setAutoDisableMissing,
    disableOnEmptyList,
    onDisableOnEmptyListChange: setDisableOnEmptyList,
    notifyEmail,
    onNotifyEmailChange: setNotifyEmail,
  };
}

export type ProviderAdvancedController = ReturnType<typeof useProviderAdvancedSettings>;
