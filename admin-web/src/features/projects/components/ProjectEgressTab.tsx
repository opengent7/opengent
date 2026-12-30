import type { components } from "@opengent/sdk";
import { SendIcon } from "~/components/icons";
import { useState } from "react";
import { useTranslation } from "react-i18next";

import { Button } from "~/components/ui/button";
import { useCan } from "~/features/access/useCan";
import { EgressRequestDialog } from "~/features/config/components/EgressRequestDialog";
import {
  EgressRequestsTable,
  type RequestStatus,
} from "~/features/config/components/EgressRequestsTable";
import { EgressRulesTable } from "~/features/config/components/EgressRulesTable";

type ProjectEgressTabProps = {
  tenant: string;
  project: components["schemas"]["Project"];
};

export function ProjectEgressTab({ tenant, project }: ProjectEgressTabProps) {
  const { t } = useTranslation("config");
  const admin = useCan("config.view");
  const [status, setStatus] = useState<RequestStatus>("pending");
  const [requesting, setRequesting] = useState(false);
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-2">
        <h2 className="text-sm font-medium">{t("egress.projectRules")}</h2>
        <EgressRulesTable tenant={tenant} projectId={project.id} projectName={project.name} />
      </section>
      <section className="flex flex-col gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-col gap-0.5">
            <h2 className="text-sm font-medium">{t("egress.tabs.requests")}</h2>
            {admin ? null : (
              <p className="text-xs text-muted-foreground">{t("egress.requestHelp")}</p>
            )}
          </div>
          {admin ? null : (
            <Button size="sm" variant="outline" onClick={() => setRequesting(true)}>
              <SendIcon data-icon="inline-start" />
              {t("egress.request")}
            </Button>
          )}
        </div>
        <EgressRequestsTable
          tenant={tenant}
          projectId={project.id}
          status={status}
          onStatusChange={setStatus}
          canDecide={admin}
        />
      </section>
      {requesting ? (
        <EgressRequestDialog
          tenant={tenant}
          projectId={project.id}
          onClose={() => setRequesting(false)}
        />
      ) : null}
    </div>
  );
}
