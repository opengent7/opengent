import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";

const MAX_INLINE_BADGES = 3;
const MAX_OVERFLOW_TOOLTIP_ITEMS = 20;

type AllowedProjectsCellProps = {
  projectIds: readonly string[];
  projects?: readonly { id: string; name: string }[];
  projectsById?: ReadonlyMap<string, string>;
};

export function AllowedProjectsCell({
  projectIds,
  projects,
  projectsById,
}: AllowedProjectsCellProps) {
  const { t } = useTranslation("config");
  if (projectIds.length === 0) {
    return <span className="text-muted-foreground">{t("allProjects")}</span>;
  }
  const lookup =
    projectsById ??
    (projects && projects.length > 0
      ? new Map(projects.map((project) => [project.id, project.name]))
      : undefined);
  const resolveName = (id: string) => lookup?.get(id) ?? id;
  const visibleIds = projectIds.slice(0, MAX_INLINE_BADGES);
  const hiddenCount = projectIds.length - visibleIds.length;
  let overflowTitle: string | undefined;
  if (hiddenCount > 0) {
    const hiddenNames = projectIds
      .slice(MAX_INLINE_BADGES, MAX_INLINE_BADGES + MAX_OVERFLOW_TOOLTIP_ITEMS)
      .map(resolveName);
    overflowTitle =
      hiddenCount > MAX_OVERFLOW_TOOLTIP_ITEMS
        ? `${hiddenNames.join(", ")} (+${hiddenCount - MAX_OVERFLOW_TOOLTIP_ITEMS})`
        : hiddenNames.join(", ");
  }
  return (
    <div className="flex flex-wrap gap-1">
      {visibleIds.map((id) => (
        <Badge key={id} variant="outline">
          {resolveName(id)}
        </Badge>
      ))}
      {hiddenCount > 0 ? (
        <Badge variant="secondary" className="tabular-nums" title={overflowTitle}>
          +{hiddenCount}
        </Badge>
      ) : null}
    </div>
  );
}
