import { useTranslation } from "react-i18next";

import { PageHeader } from "~/components/PageHeader";
import { SecretsTable } from "~/features/config/components/SecretsTable";

type SecretsPageProps = { tenant: string };

export function SecretsPage({ tenant }: SecretsPageProps) {
  const { t } = useTranslation("nav");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title={t("items.secrets")} description={t("descriptions.secrets")} />
      <SecretsTable tenant={tenant} scope="tenant" />
    </div>
  );
}
