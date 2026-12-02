import { useTranslation } from "react-i18next";

/**
 * 将后端审计动作码（如 createInstance、wakeInstance）映射为当前语言的说明文案；
 * 未登记的动作码回退为原始字符串（审计日志页与概览页共用）。
 */
export function useAuditActionLabel(): (action: string) => string {
  const { t, i18n } = useTranslation("audit");
  return (action: string) => {
    const key = `audit:actions.${action}`;
    return i18n.exists(key) ? t(key as never) : action;
  };
}

/** 将审计记录的 resource_type（如 instance、project）映射为当前语言名称，未知类型回退原值。 */
export function useAuditResourceTypeLabel(): (resourceType: string) => string {
  const { t, i18n } = useTranslation("audit");
  return (resourceType: string) => {
    const key = `audit:resourceTypes.${resourceType}`;
    return i18n.exists(key) ? t(key as never) : resourceType;
  };
}
