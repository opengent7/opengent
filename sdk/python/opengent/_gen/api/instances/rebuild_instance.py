from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_operation import InstanceOperation
from ...models.rebuild_instance_request import RebuildInstanceRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: RebuildInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:rebuild".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceOperation]]:
    if response.status_code == 202:
        response_202 = InstanceOperation.from_dict(response.json())



        return response_202

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if response.status_code == 422:
        response_422 = ErrorBody.from_dict(response.json())



        return response_422

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceOperation]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RebuildInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 重建实例

     销毁实例的计算资源与持久卷，按当前规格、Runtime 版本与 Agent 版本重新创建，再从快照恢复数据（需求文档 §5.3.7），
    期间为 `rebuilding`，完成后为 `running`。
    `running`、`hibernated`、`stopped`、`failed` 的实例先自动创建一份重建前快照（`pre_rebuild`）并从它恢复；
    快照失败时不销毁任何数据，实例转为 `failed`。指定 `snapshot_id` 时从该快照恢复（仍先创建重建前快照）。
    原为 `failed` 的沙箱实例无法创建重建前快照、而目标能保留持久卷时（自托管 OpenSandbox），从 `snapshot_id` 或最近一份可用快照
    恢复到新的一组卷，原卷不删除（发出 `instance.warning` `rebuild_from_earlier_snapshot`）；没有可用快照、或原沙箱的卷会随它删除时
    拒绝重建，不删除任何数据，操作与实例的原因为 `DATA_NOT_PROTECTED`（发出 `rebuild_data_not_protected`）。
    租户策略 `rebuild_snapshot_fallback=require_confirmation` 时不自动回退：请求没有带 `confirm_snapshot_fallback=true`
    时操作与
    实例的原因为 `SNAPSHOT_FALLBACK_NOT_CONFIRMED`，不删除任何数据（`rebuild_data_not_protected`，`reason=confirmation_r
    equired`，
    `snapshot_id` 为将要使用的快照），再次发起并确认后才从历史快照恢复。被拒绝的结果（含快照与完成时间）同时保存在实例的
    `rebuild_warning` 上，发起新的重建或重建成功时清除。
    `skip_snapshot` 跳过重建前快照，从 `snapshot_id` 或最近一份可用快照恢复（实例环境损坏、无法打包时使用；快照之后的改动会丢失）。
    所在节点失联（`unavailable`，仅管理员）或节点已移除时无法创建重建前快照，从指定或最近一份可用快照重建到其他节点。
    `target_id` 换到所属项目可用的其他执行目标；省略时保持原目标，可调度到其中任一节点。
    错误码：`NOT_FOUND`（含快照、执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（含没有可用快照、项目已归档；无法保全当前数据时
    `details.reason` 为
    `data_not_protected`）、`OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RebuildInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RebuildInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 重建实例

     销毁实例的计算资源与持久卷，按当前规格、Runtime 版本与 Agent 版本重新创建，再从快照恢复数据（需求文档 §5.3.7），
    期间为 `rebuilding`，完成后为 `running`。
    `running`、`hibernated`、`stopped`、`failed` 的实例先自动创建一份重建前快照（`pre_rebuild`）并从它恢复；
    快照失败时不销毁任何数据，实例转为 `failed`。指定 `snapshot_id` 时从该快照恢复（仍先创建重建前快照）。
    原为 `failed` 的沙箱实例无法创建重建前快照、而目标能保留持久卷时（自托管 OpenSandbox），从 `snapshot_id` 或最近一份可用快照
    恢复到新的一组卷，原卷不删除（发出 `instance.warning` `rebuild_from_earlier_snapshot`）；没有可用快照、或原沙箱的卷会随它删除时
    拒绝重建，不删除任何数据，操作与实例的原因为 `DATA_NOT_PROTECTED`（发出 `rebuild_data_not_protected`）。
    租户策略 `rebuild_snapshot_fallback=require_confirmation` 时不自动回退：请求没有带 `confirm_snapshot_fallback=true`
    时操作与
    实例的原因为 `SNAPSHOT_FALLBACK_NOT_CONFIRMED`，不删除任何数据（`rebuild_data_not_protected`，`reason=confirmation_r
    equired`，
    `snapshot_id` 为将要使用的快照），再次发起并确认后才从历史快照恢复。被拒绝的结果（含快照与完成时间）同时保存在实例的
    `rebuild_warning` 上，发起新的重建或重建成功时清除。
    `skip_snapshot` 跳过重建前快照，从 `snapshot_id` 或最近一份可用快照恢复（实例环境损坏、无法打包时使用；快照之后的改动会丢失）。
    所在节点失联（`unavailable`，仅管理员）或节点已移除时无法创建重建前快照，从指定或最近一份可用快照重建到其他节点。
    `target_id` 换到所属项目可用的其他执行目标；省略时保持原目标，可调度到其中任一节点。
    错误码：`NOT_FOUND`（含快照、执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（含没有可用快照、项目已归档；无法保全当前数据时
    `details.reason` 为
    `data_not_protected`）、`OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RebuildInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RebuildInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 重建实例

     销毁实例的计算资源与持久卷，按当前规格、Runtime 版本与 Agent 版本重新创建，再从快照恢复数据（需求文档 §5.3.7），
    期间为 `rebuilding`，完成后为 `running`。
    `running`、`hibernated`、`stopped`、`failed` 的实例先自动创建一份重建前快照（`pre_rebuild`）并从它恢复；
    快照失败时不销毁任何数据，实例转为 `failed`。指定 `snapshot_id` 时从该快照恢复（仍先创建重建前快照）。
    原为 `failed` 的沙箱实例无法创建重建前快照、而目标能保留持久卷时（自托管 OpenSandbox），从 `snapshot_id` 或最近一份可用快照
    恢复到新的一组卷，原卷不删除（发出 `instance.warning` `rebuild_from_earlier_snapshot`）；没有可用快照、或原沙箱的卷会随它删除时
    拒绝重建，不删除任何数据，操作与实例的原因为 `DATA_NOT_PROTECTED`（发出 `rebuild_data_not_protected`）。
    租户策略 `rebuild_snapshot_fallback=require_confirmation` 时不自动回退：请求没有带 `confirm_snapshot_fallback=true`
    时操作与
    实例的原因为 `SNAPSHOT_FALLBACK_NOT_CONFIRMED`，不删除任何数据（`rebuild_data_not_protected`，`reason=confirmation_r
    equired`，
    `snapshot_id` 为将要使用的快照），再次发起并确认后才从历史快照恢复。被拒绝的结果（含快照与完成时间）同时保存在实例的
    `rebuild_warning` 上，发起新的重建或重建成功时清除。
    `skip_snapshot` 跳过重建前快照，从 `snapshot_id` 或最近一份可用快照恢复（实例环境损坏、无法打包时使用；快照之后的改动会丢失）。
    所在节点失联（`unavailable`，仅管理员）或节点已移除时无法创建重建前快照，从指定或最近一份可用快照重建到其他节点。
    `target_id` 换到所属项目可用的其他执行目标；省略时保持原目标，可调度到其中任一节点。
    错误码：`NOT_FOUND`（含快照、执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（含没有可用快照、项目已归档；无法保全当前数据时
    `details.reason` 为
    `data_not_protected`）、`OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RebuildInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RebuildInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 重建实例

     销毁实例的计算资源与持久卷，按当前规格、Runtime 版本与 Agent 版本重新创建，再从快照恢复数据（需求文档 §5.3.7），
    期间为 `rebuilding`，完成后为 `running`。
    `running`、`hibernated`、`stopped`、`failed` 的实例先自动创建一份重建前快照（`pre_rebuild`）并从它恢复；
    快照失败时不销毁任何数据，实例转为 `failed`。指定 `snapshot_id` 时从该快照恢复（仍先创建重建前快照）。
    原为 `failed` 的沙箱实例无法创建重建前快照、而目标能保留持久卷时（自托管 OpenSandbox），从 `snapshot_id` 或最近一份可用快照
    恢复到新的一组卷，原卷不删除（发出 `instance.warning` `rebuild_from_earlier_snapshot`）；没有可用快照、或原沙箱的卷会随它删除时
    拒绝重建，不删除任何数据，操作与实例的原因为 `DATA_NOT_PROTECTED`（发出 `rebuild_data_not_protected`）。
    租户策略 `rebuild_snapshot_fallback=require_confirmation` 时不自动回退：请求没有带 `confirm_snapshot_fallback=true`
    时操作与
    实例的原因为 `SNAPSHOT_FALLBACK_NOT_CONFIRMED`，不删除任何数据（`rebuild_data_not_protected`，`reason=confirmation_r
    equired`，
    `snapshot_id` 为将要使用的快照），再次发起并确认后才从历史快照恢复。被拒绝的结果（含快照与完成时间）同时保存在实例的
    `rebuild_warning` 上，发起新的重建或重建成功时清除。
    `skip_snapshot` 跳过重建前快照，从 `snapshot_id` 或最近一份可用快照恢复（实例环境损坏、无法打包时使用；快照之后的改动会丢失）。
    所在节点失联（`unavailable`，仅管理员）或节点已移除时无法创建重建前快照，从指定或最近一份可用快照重建到其他节点。
    `target_id` 换到所属项目可用的其他执行目标；省略时保持原目标，可调度到其中任一节点。
    错误码：`NOT_FOUND`（含快照、执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（含没有可用快照、项目已归档；无法保全当前数据时
    `details.reason` 为
    `data_not_protected`）、`OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RebuildInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
