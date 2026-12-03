"""README 中的用法，作为可类型检查的代码保存（make sdk-python 中的 pyright 与 ruff 检查；不随包发布）。

API 变化时这里先检查失败。函数只在调用时访问平台，导入本文件没有副作用。
"""

from __future__ import annotations

import contextlib

from opengent import APIError, AsyncClient, Client, ErrorCodes, OperationError
from opengent.models import CreateInstanceRequest, ListInstancesScope


def usage() -> None:
    # 默认读取 OPENGENT_BASE_URL、OPENGENT_API_KEY（服务账号 Key 或个人 API Token）、OPENGENT_TENANT。
    with Client() as client:
        out = client.instances.create(
            body=CreateInstanceRequest(name="dev", project_id="prj_01j9z3k6x8q2w5e7r9t1y3u5i7")
        )
        try:
            client.wait_for_operation(out.operation.id)
        except OperationError as e:
            print(e.operation_id, e.code)
            raise

        for inst in client.paginate(
            lambda token: client.instances.list(scope=ListInstancesScope.TENANT, page_token=token)
        ):
            print(inst.name, inst.state)

        try:
            client.instances.start(out.instance.id)
        except APIError as e:
            if e.code == ErrorCodes.QUOTA_EXCEEDED:
                print(e.details, e.request_id)

        with contextlib.closing(client.stream_events()) as events:
            for event in events:
                if event.type == "resync":
                    break  # 重新拉取实例列表；若展示实例告警则分页重载事件历史，遇 403/404 清空缓存告警


async def usage_async() -> None:
    async with AsyncClient() as client:
        out = await client.instances.create(
            body=CreateInstanceRequest(name="dev", project_id="prj_01j9z3k6x8q2w5e7r9t1y3u5i7")
        )
        await client.wait_for_operation(out.operation.id)
        async for inst in client.paginate(
            lambda token: client.instances.list(scope=ListInstancesScope.TENANT, page_token=token)
        ):
            print(inst.name, inst.state)
