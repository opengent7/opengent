import type { components } from "@opengent/sdk";
import { SendIcon } from "lucide-react";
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

/** 项目的出站规则与放行申请（需求文档 §10.2.15）：项目管理员可以添加本项目的规则、提交放行申请，租户管理员审批。 */
export function ProjectEgressTab({ tenant, project }: ProjectEgressTabProps) {
  const { t } = useTranslation("config");
  const admin = useCan("config.view");
  const [status, setStatus] = useState<RequestStatus>("pending");
  const [requesting, setRequesting] = useState(false);
  return (
    <div className="flex flex-col gap-6">
      <section className="flex flex-col gap-2">
        <h2 className="text-base font-semibold">{t("egress.projectRules")}</h2>
        <EgressRulesTable tenant={tenant} projectId={project.id} />
      </section>
      <section className="flex flex-col gap-2">
        <div className="flex items-center justify-between">
          <h2 className="text-base font-semibold">{t("egress.tabs.requests")}</h2>
          <Button size="sm" variant="outline" onClick={() => setRequesting(true)}>
            <SendIcon data-icon="inline-start" />
            {t("egress.request")}
          </Button>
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
