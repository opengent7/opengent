import { useTranslation } from "react-i18next";

import { Badge } from "~/components/ui/badge";

type AllowedProjectsCellProps = {
  projectIds: readonly string[];
  projects?: readonly { id: string; name: string }[];
};

export function AllowedProjectsCell({ projectIds, projects }: AllowedProjectsCellProps) {
  const { t } = useTranslation("config");
  if (projectIds.length === 0) {
    return <span className="text-muted-foreground">{t("allProjects")}</span>;
  }
  return (
    <div className="flex flex-wrap gap-1">
      {projectIds.map((id) => (
        <Badge key={id} variant="outline">
          {projects?.find((p) => p.id === id)?.name ?? id}
        </Badge>
      ))}
    </div>
  );
}
