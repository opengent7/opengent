// README 中的用法，作为可类型检查的代码保存（pnpm typecheck 检查；不打包发布）：API 变化时这里先编译失败。
import {
  createClient,
  ErrorCodes,
  OpenGentApiError,
  OpenGentOperationError,
  paginate,
  streamEvents,
  waitForOperation,
} from "../src";

export async function usage(password: string, signal: AbortSignal): Promise<void> {
  // 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY、OPENGENT_TENANT。
  const client = createClient({ baseUrl: "https://opengent.example.com", tenant: "acme" });
  await client.login("alice@example.com", password);

  const { instance, operation } = await client.instances.create({
    body: { name: "dev", project_id: "prj_01j9z3k6x8q2w5e7r9t1y3u5i7" },
  });
  try {
    await waitForOperation(client, operation.id);
  } catch (e) {
    if (e instanceof OpenGentOperationError) console.log(e.operationId, e.code);
    throw e;
  }

  for await (const inst of paginate((page_token) =>
    client.instances.list({ query: { scope: "tenant", page_token } }),
  )) {
    console.log(inst.name, inst.state);
  }

  try {
    await client.instances.start({ path: { instance: instance.id } });
  } catch (e) {
    if (e instanceof OpenGentApiError && e.code === ErrorCodes.QUOTA_EXCEEDED) {
      console.log(e.details, e.requestId);
    }
  }

  for await (const event of streamEvents(client, { signal })) {
    if (event.type === "resync") {
      // 重新拉取实例列表；若展示实例告警则分页重载事件历史，遇 403/404 清空缓存告警
    }
  }
}
