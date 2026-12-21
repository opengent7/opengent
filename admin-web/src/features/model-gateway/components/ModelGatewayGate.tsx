import { LockIcon } from "~/components/icons";
import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "~/components/ui/empty";
import { useCan } from "~/features/access/useCan";

type ModelGatewayGateProps = { children: ReactNode };

export function ModelGatewayGate({ children }: ModelGatewayGateProps) {
  const { t } = useTranslation("modelGateway");
  const allowed = useCan("model_gateway.manage");
  if (allowed) return children;
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <LockIcon />
        </EmptyMedia>
        <EmptyTitle>{t("gate.title")}</EmptyTitle>
        <EmptyDescription>{t("gate.description")}</EmptyDescription>
      </EmptyHeader>
    </Empty>
  );
}
