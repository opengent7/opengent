// 契约测试：对运行中的平台执行 sdk/testdata/contract.json 中的用例（AGENTS.md §7）。
// 需要环境变量 OPENGENT_BASE_URL 与 OPENGENT_CONTRACT_STATE（e2e 状态文件路径）；未设置时跳过。
import { readFileSync } from "node:fs";

import { describe, expect, it } from "vite-plus/test";

import { createClient, OpenGentApiError, type OpenGentClient } from "../src/index";
import { operations } from "../src/gen/operations";

type Case = {
  name: string;
  as: "member" | "other";
  tenant?: string;
  operation: string;
  args?: Record<string, unknown>;
  expect: { ok?: boolean; has?: string[]; error?: string; status?: number };
};

const env =
  (globalThis as { process?: { env: Record<string, string | undefined> } }).process?.env ?? {};
const statePath = env.OPENGENT_CONTRACT_STATE;
const cases = (
  JSON.parse(readFileSync(new URL("../../testdata/contract.json", import.meta.url), "utf8")) as {
    cases: Case[];
  }
).cases;

// operationId → 命名空间与方法名。
const byOperationId = new Map<string, [string, string]>();
for (const [ns, methods] of Object.entries(operations)) {
  for (const [name, def] of Object.entries(methods)) byOperationId.set(def.operationId, [ns, name]);
}

describe.skipIf(!statePath)("contract", () => {
  const state = statePath
    ? (JSON.parse(readFileSync(statePath, "utf8")) as Record<string, string>)
    : {};
  const clients = new Map<string, Promise<OpenGentClient>>();
  const clientFor = (who: Case["as"], tenant?: string) => {
    const key = `${who}:${tenant ?? ""}`;
    if (!clients.has(key)) {
      clients.set(
        key,
        (async () => {
          const c = createClient({ tenant: tenant === "$tenant" ? state.tenant : tenant });
          const [email, password] =
            who === "member"
              ? [state.member_email, state.member_password]
              : [state.other_email, state.other_password];
          await c.login(email!, password!, "sdk-contract");
          return c;
        })(),
      );
    }
    return clients.get(key)!;
  };

  for (const tc of cases) {
    it(tc.name, async () => {
      const target = byOperationId.get(tc.operation);
      expect(target, `unknown operation ${tc.operation}`).toBeDefined();
      const [ns, method] = target!;
      const client = (await clientFor(tc.as, tc.tenant)) as unknown as Record<
        string,
        Record<string, (a?: unknown) => Promise<unknown>>
      >;
      const result = await client[ns]![method]!(tc.args).then(
        (data) => ({ data }),
        (error: unknown) => ({ error }),
      );
      if (tc.expect.error) {
        expect("error" in result && result.error).toBeInstanceOf(OpenGentApiError);
        const err = (result as { error: OpenGentApiError }).error;
        expect(err.code).toBe(tc.expect.error);
        if (tc.expect.status) expect(err.status).toBe(tc.expect.status);
        expect(err.requestId).toBeTruthy();
      } else {
        expect("error" in result ? result.error : undefined).toBeUndefined();
        for (const field of tc.expect.has ?? [])
          expect((result as { data: Record<string, unknown> }).data).toHaveProperty(field);
      }
    });
  }
});
