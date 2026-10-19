# OpenGent Python SDK

OpenGent 平台 API 的 Python 客户端（AGENTS.md §7），PyPI 包 `opengent`，Python 3.10+，同步与异步两套接口。

- 生成层 `opengent/_gen/` 来自 `server/api/openapi.yaml`（openapi-python-client），不要手改。
- `opengent/_resources.py`、`opengent/_errorcodes.py` 由 `scripts/generate.py` 生成。
- 其余文件是封装层：认证与令牌刷新、租户头、重试与幂等、错误类型、分页、等待操作完成、事件流重连。

```python
from opengent import APIError, Client, ErrorCodes
from opengent.models import CreateInstanceRequest

# 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY（服务账号 Key 或个人 API Token）、OPENGENT_TENANT。
with Client() as client:
    out = client.instances.create(body=CreateInstanceRequest(name="dev", project_id="prj_…", owner_id="usr_…"))
    client.wait_for_operation(out.operation.id)

    for inst in client.paginate(lambda token: client.instances.list(scope="tenant", page_token=token)):
        print(inst.name, inst.state)

    try:
        client.instances.start("ins_…")
    except APIError as e:
        if e.code == ErrorCodes.QUOTA_EXCEEDED:
            print(e.details)

    for event in client.stream_events():
        if event.type == "resync":
            ...  # 重新拉取列表
```

异步：`AsyncClient` 的参数相同，方法为协程（`await client.instances.create(...)`），`paginate` 与 `stream_events` 是异步迭代器。

## 约定

- **命名：** 资源命名空间取 OpenAPI 的 tag（`instances`、`audit_logs`…），方法名取 operationId 去掉资源名词并转为 snake_case（`createInstance` → `instances.create`，`keepInstanceAwake` → `instances.keep_awake`），规则与 TypeScript、Go SDK 相同。路径参数按位置传入，其余参数按关键字传入。方法返回成功响应体（`opengent.models` 中的模型），非 2xx 抛出 `APIError`。
- **租户：** 租户头由客户端统一注入（`tenant` 参数、`set_tenant()` 或 `OPENGENT_TENANT`）。
- **认证：** `api_key` 或 `OPENGENT_API_KEY` 作为 Bearer 发送，不刷新。用户登录（`login()` 或 `access_token` + `refresh_token`）时，401 会刷新一次后重试。
- **幂等：** 已认证的 POST / PATCH 自动带随机 `Idempotency-Key`（`auto_idempotency=False` 关闭），重试时复用同一个。登录等公开接口不带。
- **重试：** 网络错误与 429 / 502 / 503 / 504 只对幂等请求重试，遵循 `Retry-After`。
- **业务规则：** SDK 不内置状态矩阵、配额等业务规则，以服务端返回为准。
- **其他接口：** `client.request(method, path, ...)` 可以调用任意接口。上传二进制（Skill / 插件压缩包）的接口暂未收录在命名空间中，用 `client.raw` 配合 httpx 调用。

## 开发

```bash
uv sync --python 3.10
uv run python scripts/generate.py   # make gen 也会执行
make sdk-python                     # ruff、pyright、pytest
OPENGENT_BASE_URL=… OPENGENT_CONTRACT_STATE=… uv run pytest tests/test_contract.py
```
