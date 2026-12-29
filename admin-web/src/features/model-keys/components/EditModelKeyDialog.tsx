import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import type { ModelVirtualKey } from "~/features/model-keys/api";

export type UpdateModelKeyInput = {
  name: string;
  model_patterns: string[];
  route_group_ids: string[];
  instance_id?: string;
  budget_usd_daily: number;
  budget_usd_monthly: number;
  budget_tokens_daily: number;
  max_concurrency: number;
};

export function buildUpdateModelKeyBody(input: UpdateModelKeyInput, includeInstance: boolean) {
  return {
    name: input.name,
    model_patterns: input.model_patterns,
    route_group_ids: input.route_group_ids,
    ...(includeInstance ? { instance_id: input.instance_id ?? "" } : {}),
    budget_usd_daily: input.budget_usd_daily,
    budget_usd_monthly: input.budget_usd_monthly,
    budget_tokens_daily: input.budget_tokens_daily,
    max_concurrency: input.max_concurrency,
  };
}

export type EditModelKeyDialogProps = {
  tenant: string;
  modelKey: ModelVirtualKey;
  scope?: "mine" | "tenant";
  allowInstancePicker?: boolean;
  onSave: (input: UpdateModelKeyInput) => Promise<void>;
  onClose: () => void;
};

const loadEditModelKeyDialogBody = () =>
  import("~/features/model-keys/components/EditModelKeyDialogBody").then((m) => ({
    default: m.EditModelKeyDialogBody,
  }));

export function EditModelKeyDialog(props: EditModelKeyDialogProps) {
  return (
    <LazyDialogBoundary
      load={loadEditModelKeyDialogBody}
      componentProps={props}
      onClose={props.onClose}
    />
  );
}
