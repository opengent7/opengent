import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { Field, FieldLabel } from "~/components/ui/field";
import { Input } from "~/components/ui/input";
import { OptionSelect } from "~/features/config/components/OptionSelect";
import { providerPluginsQuery } from "~/features/model-gateway/api";

const APPROVAL_DEFAULT = "__default__";
const APPROVAL_MANUAL = "__manual__";

export type ActiveEvalApproval = {
  id: string;
  label: string;
};

export function useActiveEvalApprovals(tenant: string): ActiveEvalApproval[] {
  const providerPlugins = useQuery({ ...providerPluginsQuery(tenant), retry: false });
  return (providerPlugins.data?.items ?? []).flatMap((p) =>
    p.active_eval_approval
      ? [
          {
            id: p.active_eval_approval.id,
            label: `${p.display_name || p.provider_id || p.spec} (${p.active_eval_approval.id})`,
          },
        ]
      : [],
  );
}

type EvalApprovalFieldProps = {
  label: string;
  selectLabel?: string;
  inputId?: string;
  value: string;
  manual: boolean;
  approvals: readonly ActiveEvalApproval[];
  defaultOptionLabel: string;
  manualOptionLabel: string;
  inputPlaceholder: string;
  emptyHint?: ReactNode;
  onChange: (value: string, manual: boolean) => void;
};

export function EvalApprovalField({
  label,
  selectLabel,
  inputId,
  value,
  manual,
  approvals,
  defaultOptionLabel,
  manualOptionLabel,
  inputPlaceholder,
  emptyHint,
  onChange,
}: EvalApprovalFieldProps) {
  const isKnownApproval = value !== "" && approvals.some((a) => a.id === value);
  const showManual = manual || (value !== "" && !isKnownApproval);
  const selectValue = manual
    ? APPROVAL_MANUAL
    : value
      ? isKnownApproval
        ? value
        : APPROVAL_MANUAL
      : APPROVAL_DEFAULT;

  return (
    <Field>
      <FieldLabel htmlFor={inputId}>{label}</FieldLabel>
      <OptionSelect
        label={selectLabel ?? label}
        value={selectValue}
        options={[
          { value: APPROVAL_DEFAULT, label: defaultOptionLabel },
          ...approvals.map((a) => ({ value: a.id, label: a.label })),
          { value: APPROVAL_MANUAL, label: manualOptionLabel },
        ]}
        onChange={(v) => {
          if (v === APPROVAL_DEFAULT) {
            onChange("", false);
          } else if (v === APPROVAL_MANUAL) {
            onChange(value, true);
          } else {
            onChange(v, false);
          }
        }}
      />
      {showManual ? (
        <Input
          id={inputId}
          className="mt-1.5 font-mono text-xs"
          value={value}
          onChange={(e) => onChange(e.target.value, manual)}
          placeholder={inputPlaceholder}
        />
      ) : approvals.length === 0 ? (
        emptyHint
      ) : null}
    </Field>
  );
}
