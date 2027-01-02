import type { RouteContentRouting } from "~/features/model-gateway/api";

export type ContentRoutingValidationError =
  | { kind: "emptyRule"; ruleName: string }
  | { kind: "charRange"; ruleName: string }
  | { kind: "decisionModel" };

export function validateContentRouting(
  cr: RouteContentRouting | undefined,
): ContentRoutingValidationError | null {
  if (!cr) return null;
  for (const r of cr.rules ?? []) {
    const hasCondition =
      r.has_tools !== undefined ||
      r.has_images !== undefined ||
      r.min_message_chars !== undefined ||
      r.max_message_chars !== undefined ||
      (r.keywords?.some((kw) => kw.trim() !== "") ?? false);
    if (!hasCondition) {
      return { kind: "emptyRule", ruleName: r.name || "rule" };
    }
    if (
      r.min_message_chars !== undefined &&
      r.max_message_chars !== undefined &&
      r.min_message_chars > r.max_message_chars
    ) {
      return { kind: "charRange", ruleName: r.name || "rule" };
    }
  }
  if (cr.decision_model?.provider_id && !cr.decision_model.backend_model?.trim()) {
    return { kind: "decisionModel" };
  }
  return null;
}
