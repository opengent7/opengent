from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.quota_limits import QuotaLimits
from ...models.scope_quota import ScopeQuota
from ...types import UNSET, Response, Unset


def _get_kwargs(
    project: str,
    *,
    body: QuotaLimits,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/projects/{project}/quota".format(project=project,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ScopeQuota]]:
    if response.status_code == 200:
        response_200 = ScopeQuota.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ScopeQuota]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: QuotaLimits,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ScopeQuota]]:
    """ 设置项目配额

     租户管理员。整体替换；空值表示该项不在项目级限制。项目配额之和可以超过租户上限，实际以租户上限为准。`custom_images` 限制
    该项目的项目自用镜像数（创建镜像时检查，已有镜像不受影响）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
            镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ScopeQuota]]
     """


    kwargs = _get_kwargs(
        project=project,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: QuotaLimits,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ScopeQuota]]:
    """ 设置项目配额

     租户管理员。整体替换；空值表示该项不在项目级限制。项目配额之和可以超过租户上限，实际以租户上限为准。`custom_images` 限制
    该项目的项目自用镜像数（创建镜像时检查，已有镜像不受影响）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
            镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ScopeQuota]
     """


    return sync_detailed(
        project=project,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: QuotaLimits,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ScopeQuota]]:
    """ 设置项目配额

     租户管理员。整体替换；空值表示该项不在项目级限制。项目配额之和可以超过租户上限，实际以租户上限为准。`custom_images` 限制
    该项目的项目自用镜像数（创建镜像时检查，已有镜像不受影响）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
            镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ScopeQuota]]
     """


    kwargs = _get_kwargs(
        project=project,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: QuotaLimits,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ScopeQuota]]:
    """ 设置项目配额

     租户管理员。整体替换；空值表示该项不在项目级限制。项目配额之和可以超过租户上限，实际以租户上限为准。`custom_images` 限制
    该项目的项目自用镜像数（创建镜像时检查，已有镜像不受影响）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
            镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ScopeQuota]
     """


    return (await asyncio_detailed(
        project=project,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
