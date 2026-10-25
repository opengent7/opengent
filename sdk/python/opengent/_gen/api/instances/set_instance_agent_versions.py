from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance import Instance
from ...models.set_instance_agent_versions_request import (
    SetInstanceAgentVersionsRequest,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: SetInstanceAgentVersionsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/instances/{instance}/agent-versions".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Instance]]:
    if response.status_code == 200:
        response_200 = Instance.from_dict(response.json())



        return response_200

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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Instance]]:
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
    body: SetInstanceAgentVersionsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Instance]]:
    r""" 为实例选择 Agent 版本

     成员为自己的实例选择内置 Agent（`claude-code`、`codex`）的已发布版本（需求文档 §9.5\"成员选择\"，待确认第 249 项）。整体替换：
    省略的 Agent 与空字符串表示不选择（跟随租户的固定版本或通道）。要求租户的 Agent 制品策略打开 `member_version_choice`，否则
    `PERMISSION_DENIED`（`details.reason=member_version_choice_disabled`）；设置为空映射总是允许（清除选择）。版本必须已发布
    （`published`），否则 `INVALID_ARGUMENT`（`details.field=agent_versions`）。所有者、所在项目的项目管理员与租户管理员可以修改，
    其他人 `NOT_FOUND`。只在实例使用制品时生效（Agent CLI 来源为 `package`、Docker 与 SSH 机器），在实例下次启动、唤醒或重启时
    生效；选择的版本之后被拉黑时退回租户的固定版本或通道，租户关闭开关后选择被忽略（保留，不删除）。写审计。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（删除中或已清除）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceAgentVersionsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Instance]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetInstanceAgentVersionsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Instance]]:
    r""" 为实例选择 Agent 版本

     成员为自己的实例选择内置 Agent（`claude-code`、`codex`）的已发布版本（需求文档 §9.5\"成员选择\"，待确认第 249 项）。整体替换：
    省略的 Agent 与空字符串表示不选择（跟随租户的固定版本或通道）。要求租户的 Agent 制品策略打开 `member_version_choice`，否则
    `PERMISSION_DENIED`（`details.reason=member_version_choice_disabled`）；设置为空映射总是允许（清除选择）。版本必须已发布
    （`published`），否则 `INVALID_ARGUMENT`（`details.field=agent_versions`）。所有者、所在项目的项目管理员与租户管理员可以修改，
    其他人 `NOT_FOUND`。只在实例使用制品时生效（Agent CLI 来源为 `package`、Docker 与 SSH 机器），在实例下次启动、唤醒或重启时
    生效；选择的版本之后被拉黑时退回租户的固定版本或通道，租户关闭开关后选择被忽略（保留，不删除）。写审计。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（删除中或已清除）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceAgentVersionsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Instance]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetInstanceAgentVersionsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Instance]]:
    r""" 为实例选择 Agent 版本

     成员为自己的实例选择内置 Agent（`claude-code`、`codex`）的已发布版本（需求文档 §9.5\"成员选择\"，待确认第 249 项）。整体替换：
    省略的 Agent 与空字符串表示不选择（跟随租户的固定版本或通道）。要求租户的 Agent 制品策略打开 `member_version_choice`，否则
    `PERMISSION_DENIED`（`details.reason=member_version_choice_disabled`）；设置为空映射总是允许（清除选择）。版本必须已发布
    （`published`），否则 `INVALID_ARGUMENT`（`details.field=agent_versions`）。所有者、所在项目的项目管理员与租户管理员可以修改，
    其他人 `NOT_FOUND`。只在实例使用制品时生效（Agent CLI 来源为 `package`、Docker 与 SSH 机器），在实例下次启动、唤醒或重启时
    生效；选择的版本之后被拉黑时退回租户的固定版本或通道，租户关闭开关后选择被忽略（保留，不删除）。写审计。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（删除中或已清除）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceAgentVersionsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Instance]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SetInstanceAgentVersionsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Instance]]:
    r""" 为实例选择 Agent 版本

     成员为自己的实例选择内置 Agent（`claude-code`、`codex`）的已发布版本（需求文档 §9.5\"成员选择\"，待确认第 249 项）。整体替换：
    省略的 Agent 与空字符串表示不选择（跟随租户的固定版本或通道）。要求租户的 Agent 制品策略打开 `member_version_choice`，否则
    `PERMISSION_DENIED`（`details.reason=member_version_choice_disabled`）；设置为空映射总是允许（清除选择）。版本必须已发布
    （`published`），否则 `INVALID_ARGUMENT`（`details.field=agent_versions`）。所有者、所在项目的项目管理员与租户管理员可以修改，
    其他人 `NOT_FOUND`。只在实例使用制品时生效（Agent CLI 来源为 `package`、Docker 与 SSH 机器），在实例下次启动、唤醒或重启时
    生效；选择的版本之后被拉黑时退回租户的固定版本或通道，租户关闭开关后选择被忽略（保留，不删除）。写审计。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（删除中或已清除）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SetInstanceAgentVersionsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Instance]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
