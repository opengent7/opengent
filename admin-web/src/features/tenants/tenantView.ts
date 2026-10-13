import { api } from "~/api/client";

const KEY = "opengent:tenant-view:";

/**
 * 超级管理员进入非成员租户的租户视图时写一条审计标记（需求文档 §10.2.14）；同一浏览器会话内每个租户只记录一次。
 */
export async function recordTenantView(tenantID: string): Promise<void> {
  try {
    if (sessionStorage.getItem(KEY + tenantID)) return;
  } catch {
    // sessionStorage 不可用时每次进入都记录。
  }
  await api.platform.enterTenantView({ path: { tenant: tenantID } });
  try {
    sessionStorage.setItem(KEY + tenantID, "1");
  } catch {
    // 同上。
  }
}
