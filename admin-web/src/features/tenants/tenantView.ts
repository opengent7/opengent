import { api } from "~/api/client";

const KEY = "opengent:tenant-view:";

export async function recordTenantView(tenantID: string): Promise<void> {
  try {
    if (sessionStorage.getItem(KEY + tenantID)) return;
  } catch {}
  await api.platform.enterTenantView({ path: { tenant: tenantID } });
  try {
    sessionStorage.setItem(KEY + tenantID, "1");
  } catch {}
}
