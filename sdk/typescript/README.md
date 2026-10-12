# @opengent/sdk

OpenGent 平台 API 的 TypeScript 客户端（AGENTS.md §7）。生成层来自 `server/api/openapi.yaml`（`src/gen/`，不要手改）；
封装层提供认证与令牌刷新、租户头、错误类型、重试、分页、等待操作完成与事件流重连。浏览器与 Node.js 24 均可使用。

```ts
import { createClient, paginate, waitForOperation, streamEvents, OpenGentApiError, ErrorCodes } from "@opengent/sdk";

// 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY、OPENGENT_TENANT。
const client = createClient({ baseUrl: "https://opengent.example.com", tenant: "acme" });
await client.login("alice@example.com", password); // Refresh Token 以响应体下发；浏览器用 credentials: "include" 走 Cookie

const { instance, operation } = await client.instances.create({ body: { name: "dev", project_id: "prj_…" } });
await waitForOperation(client, operation.id);

for await (const inst of paginate((page_token) => client.instances.list({ query: { scope: "tenant", page_token } }))) {
  console.log(inst.name, inst.state);
}

try {
  await client.instances.start({ path: { instance: instance.id } });
} catch (e) {
  if (e instanceof OpenGentApiError && e.code === ErrorCodes.QUOTA_EXCEEDED) console.log(e.details);
}

for await (const event of streamEvents(client, { signal })) {
  if (event.type === "resync") { /* 重新拉取列表 */ }
}
```

## 约定

- 资源命名空间取 OpenAPI 的 tag（`instances`、`auditLogs`…），方法名取 operationId 去掉资源名词（`createInstance` → `instances.create`，`keepInstanceAwake` → `instances.keepAwake`）。参数为 `{ path, query, body, headers, signal }`，类型来自 OpenAPI。
- 401 时用 Refresh Token 刷新一次并重试（并发请求共用一次刷新）；API Key 不刷新。网络错误与 429 / 502 / 503 / 504 只对幂等请求重试（GET / HEAD / PUT / DELETE，或带 `Idempotency-Key` 的请求）。
- SDK 不内置状态矩阵、配额等业务规则，以服务端返回为准。

## 开发

```bash
pnpm -C sdk/typescript gen        # 由 openapi.yaml 生成 src/gen（make gen 也会执行）
pnpm -C sdk/typescript typecheck
pnpm -C sdk/typescript test       # 单元测试；契约测试在 OPENGENT_CONTRACT_STATE 设置时运行
pnpm -C sdk/typescript build      # vp pack：ESM + CJS + 类型声明
E2E_SDK=1 make e2e-m1a            # 对 Compose 环境运行 sdk/testdata/contract.json 中的契约用例
```
