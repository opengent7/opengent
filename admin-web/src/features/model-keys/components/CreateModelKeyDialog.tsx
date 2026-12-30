import { LazyDialogBoundary } from "~/components/LazyDialogBoundary";
import type { CreatedModelVirtualKey } from "~/features/model-keys/api";

export type CreateModelKeyInput = {
  project_id: string;
  name: string;
  ttl_days: number;
  model_patterns: string[];
  route_group_ids?: string[];
  instance_id?: string;
  budget_usd_daily?: number;
  budget_usd_monthly?: number;
  budget_tokens_daily?: number;
  max_concurrency?: number;
};

export function buildCreateModelKeyBody(input: CreateModelKeyInput) {
  return {
    project_id: input.project_id,
    name: input.name || undefined,
    ttl_days: input.ttl_days,
    model_patterns: input.model_patterns.length > 0 ? input.model_patterns : undefined,
    ...(input.route_group_ids && input.route_group_ids.length > 0
      ? { route_group_ids: input.route_group_ids }
      : {}),
    ...(input.instance_id ? { instance_id: input.instance_id } : {}),
    ...(input.budget_usd_daily !== undefined ? { budget_usd_daily: input.budget_usd_daily } : {}),
    ...(input.budget_usd_monthly !== undefined
      ? { budget_usd_monthly: input.budget_usd_monthly }
      : {}),
    ...(input.budget_tokens_daily !== undefined
      ? { budget_tokens_daily: input.budget_tokens_daily }
      : {}),
    ...(input.max_concurrency !== undefined ? { max_concurrency: input.max_concurrency } : {}),
  };
}

export type CreateModelKeyDialogProps = {
  tenant: string;
  maxTTLDays: number;
  defaultTTLDays: number;
  onCreate: (input: CreateModelKeyInput) => Promise<CreatedModelVirtualKey>;
  onClose: () => void;
};

const loadCreateModelKeyDialogBody = () =>
  import("~/features/model-keys/components/CreateModelKeyDialogBody").then((m) => ({
    default: m.CreateModelKeyDialogBody,
  }));

export function CreateModelKeyDialog(props: CreateModelKeyDialogProps) {
  return (
    <LazyDialogBoundary
      load={loadCreateModelKeyDialogBody}
      componentProps={props}
      onClose={props.onClose}
    />
  );
}
