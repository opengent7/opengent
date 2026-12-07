import { useTranslation } from "react-i18next";

export function useAuditActionLabel(): (action: string) => string {
  const { t, i18n } = useTranslation("audit");
  return (action: string) => {
    const key = `audit:actions.${action}`;
    return i18n.exists(key) ? t(key as never) : action;
  };
}

export function useAuditResourceTypeLabel(): (resourceType: string) => string {
  const { t, i18n } = useTranslation("audit");
  return (resourceType: string) => {
    const key = `audit:resourceTypes.${resourceType}`;
    return i18n.exists(key) ? t(key as never) : resourceType;
  };
}
