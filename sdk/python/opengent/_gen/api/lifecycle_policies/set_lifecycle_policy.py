from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.lifecycle_policy import LifecyclePolicy
from ...models.lifecycle_policy_level import LifecyclePolicyLevel
from ...models.lifecycle_settings import LifecycleSettings
from ...types import UNSET, Response, Unset


def _get_kwargs(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    body: LifecycleSettings,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/lifecycle-policies/{level}/{scope_id}".format(level=level,scope_id=scope_id,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LifecyclePolicy]]:
    if response.status_code == 200:
        response_200 = LifecyclePolicy.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LifecyclePolicy]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: LifecycleSettings,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LifecyclePolicy]]:
    """ 设置某一层的策略

     整体替换该层的设置（未提供的字段继承上一层）。租户管理员可以在租户、项目、执行目标、实例规格层设置平台范围内的任意值；
    项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，数值不超过租户的生效值；实例层（所有者或管理员）
    只能设置存活时间，不超过上级生效值，且需要上级允许成员调整（需求文档 §5.3.1、§5.3.6，D-029）。
    存活时间 `idle_timeout_minutes` 为 0 表示不自动休眠，否则为 10 分钟 – 30 天。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (LifecycleSettings): 一层策略中设置的值；未出现的字段继承上一层

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LifecyclePolicy]]
     """


    kwargs = _get_kwargs(
        level=level,
scope_id=scope_id,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: LifecycleSettings,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LifecyclePolicy]]:
    """ 设置某一层的策略

     整体替换该层的设置（未提供的字段继承上一层）。租户管理员可以在租户、项目、执行目标、实例规格层设置平台范围内的任意值；
    项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，数值不超过租户的生效值；实例层（所有者或管理员）
    只能设置存活时间，不超过上级生效值，且需要上级允许成员调整（需求文档 §5.3.1、§5.3.6，D-029）。
    存活时间 `idle_timeout_minutes` 为 0 表示不自动休眠，否则为 10 分钟 – 30 天。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (LifecycleSettings): 一层策略中设置的值；未出现的字段继承上一层

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LifecyclePolicy]
     """


    return sync_detailed(
        level=level,
scope_id=scope_id,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: LifecycleSettings,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LifecyclePolicy]]:
    """ 设置某一层的策略

     整体替换该层的设置（未提供的字段继承上一层）。租户管理员可以在租户、项目、执行目标、实例规格层设置平台范围内的任意值；
    项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，数值不超过租户的生效值；实例层（所有者或管理员）
    只能设置存活时间，不超过上级生效值，且需要上级允许成员调整（需求文档 §5.3.1、§5.3.6，D-029）。
    存活时间 `idle_timeout_minutes` 为 0 表示不自动休眠，否则为 10 分钟 – 30 天。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (LifecycleSettings): 一层策略中设置的值；未出现的字段继承上一层

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LifecyclePolicy]]
     """


    kwargs = _get_kwargs(
        level=level,
scope_id=scope_id,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    level: LifecyclePolicyLevel,
    scope_id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: LifecycleSettings,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LifecyclePolicy]]:
    """ 设置某一层的策略

     整体替换该层的设置（未提供的字段继承上一层）。租户管理员可以在租户、项目、执行目标、实例规格层设置平台范围内的任意值；
    项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，数值不超过租户的生效值；实例层（所有者或管理员）
    只能设置存活时间，不超过上级生效值，且需要上级允许成员调整（需求文档 §5.3.1、§5.3.6，D-029）。
    存活时间 `idle_timeout_minutes` 为 0 表示不自动休眠，否则为 10 分钟 – 30 天。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        level (LifecyclePolicyLevel):
        scope_id (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (LifecycleSettings): 一层策略中设置的值；未出现的字段继承上一层

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LifecyclePolicy]
     """


    return (await asyncio_detailed(
        level=level,
scope_id=scope_id,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
