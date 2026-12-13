import type { RouteGroup, RouteMember } from "~/features/model-gateway/api";

export type RouteGroupDetachImpact = "republish" | "disable" | "draft";

export type AffectedRouteGroup = {
  id: string;
  name: string;
  modelSlug: string;
  impact: RouteGroupDetachImpact;
  decisionModelCleared?: boolean;
};

type DecisionModel = NonNullable<NonNullable<RouteGroup["content_routing"]>["decision_model"]>;

export function computeAffectedRouteGroups(
  groups: readonly RouteGroup[] | undefined,
  matchMember: (m: RouteMember) => boolean,
  matchDecision?: (dm: DecisionModel) => boolean,
): AffectedRouteGroup[] {
  if (!groups || groups.length === 0) return [];
  const out: AffectedRouteGroup[] = [];
  for (const g of groups) {
    const members = g.members ?? [];
    const removed = members.filter(matchMember);
    const dm = g.content_routing?.decision_model;
    const decisionMatched = Boolean(dm && matchDecision?.(dm));
    if (removed.length === 0 && !decisionMatched) continue;

    let impact: RouteGroupDetachImpact = "draft";
    if (g.status === "published") {
      const survivingEnabled = members.filter((m) => !matchMember(m) && m.enabled !== false);
      const removedIds = new Set(
        removed.map((m) => m.id).filter((id): id is string => Boolean(id)),
      );
      let manualPickRemoved = false;
      if (g.strategy === "manual") {
        if (g.manual_member_ref) {
          manualPickRemoved = removedIds.has(g.manual_member_ref);
        } else {
          const firstEnabled = members.find((m) => m.enabled !== false);
          manualPickRemoved = Boolean(firstEnabled && matchMember(firstEnabled));
        }
      }
      impact = survivingEnabled.length === 0 || manualPickRemoved ? "disable" : "republish";
    }

    out.push({
      id: g.id,
      name: g.name,
      modelSlug: g.model_slug,
      impact,
      decisionModelCleared: decisionMatched,
    });
  }
  return out;
}
