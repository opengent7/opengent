# OpenGent Python SDK

OpenGent 平台 API 的 Python 客户端，PyPI 包 `opengent`，Python 3.10+，同步与异步两套接口。

- `opengent/_models.py`、`opengent/_resources.py`、`opengent/_errorcodes.py`、`opengent/_idempotency.py` 由 `scripts/generate.py` 直接从 `server/api/openapi.yaml` 生成，不要手改。
- 其余文件是封装层：认证与令牌刷新、租户头、重试与幂等、错误类型、分页、等待操作完成、事件流重连。

下面是用法概览；同样的流程（含异步版本）以可类型检查的代码保存在 [`examples/usage.py`](examples/usage.py)，`make sdk-python` 中的 pyright 与 ruff 会检查它与 API 一致。

```python
import contextlib

from opengent import APIError, Client, ErrorCodes
from opengent.models import CreateInstanceRequest, ListInstancesScope

# 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY（服务账号 Key 或个人 API Token）、OPENGENT_TENANT。
with Client() as client:
    out = client.instances.create(body=CreateInstanceRequest(name="dev", project_id="prj_…", owner_id="usr_…"))
    client.wait_for_operation(out.operation.id)

    for inst in client.paginate(
        lambda token: client.instances.list(scope=ListInstancesScope.TENANT, page_token=token)
    ):
        print(inst.name, inst.state)

    try:
        client.instances.start("ins_…")
    except APIError as e:
        if e.code == ErrorCodes.QUOTA_EXCEEDED:
            print(e.details)

    with contextlib.closing(client.stream_events()) as events:
        for event in events:
            if event.type == "resync":
                break  # 重新拉取实例列表；若展示实例告警则分页重载事件历史，遇 403/404 清空缓存告警
```

异步：`AsyncClient` 的参数相同，方法为协程（`await client.instances.create(...)`），`paginate` 与 `stream_events` 是异步迭代器。

## 约定

- **命名：** 资源命名空间取 OpenAPI 的 tag（`instances`、`audit_logs`…），方法名取 operationId 去掉资源名词并转为 snake_case（`createInstance` → `instances.create`，`keepInstanceAwake` → `instances.keep_awake`），规则与 TypeScript、Go SDK 相同。路径参数按位置传入，其余参数按关键字传入。方法返回成功响应体（`opengent.models` 中的模型），非 2xx 抛出 `APIError`。
- **租户：** 租户头由客户端统一注入（`tenant` 参数、`set_tenant()` 或 `OPENGENT_TENANT`）。
- **认证：** `api_key` 或 `OPENGENT_API_KEY` 作为 Bearer 发送，不刷新。用户登录（`login()` 或 `access_token` + `refresh_token`）时，401 会刷新一次后重试。
- **幂等：** 只为契约声明了 `Idempotency-Key` 的已认证写请求自动生成幂等键（`auto_idempotency=False` 关闭），重试时复用同一个；表由 `make gen` 从 spec 生成（`opengent/_idempotency.py`），规则与 Go、TypeScript SDK 相同。公开写接口与返回一次性凭据的接口（个人 API Token、服务账号 Key、注册令牌、Gateway 票据、实例配对、创建租户等）服务端不重放，SDK 不附加幂等键，即使调用方显式提供也不自动重试。
- **重试：** 网络错误与 429 / 502 / 503 / 504 只对 GET / HEAD，或契约声明了幂等且带键的写请求重试，遵循 `Retry-After`。
- **业务规则：** SDK 不内置状态矩阵、配额等业务规则，以服务端返回为准。
- **二进制上传与自定义接口：** `Client` 与 `AsyncClient` 直接提供 `upload_skill_version`、`upload_agent_plugin_version`、`upload_agent_artifact`、`probe_skill_zip` 与 `batch_import_skills_zip`（支持传入 `bytes` 或 `Path`，自动处理 `application/zip`、`application/gzip` 与 `multipart/form-data`）；其他任意接口可用 `client.request(method, path, ...)` 或底层的 `client.raw`（已带认证、租户与重试的 `httpx.Client` / `httpx.AsyncClient`）调用。

## 开发

```bash
uv sync --python 3.10
uv run python scripts/generate.py   # make gen 也会执行
make sdk-python                     # ruff、pyright、pytest
OPENGENT_BASE_URL=… OPENGENT_CONTRACT_STATE=… uv run pytest tests/test_contract.py
```
