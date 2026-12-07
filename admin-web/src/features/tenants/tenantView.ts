import { api } from "~/api/client";

const KEY = "opengent:tenant-view:";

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
