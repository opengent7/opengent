from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_provider import ModelGatewayProvider
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/providers/{provider}:check-management".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    if response.status_code == 200:
        response_200 = ModelGatewayProvider.from_dict(response.json())



        return response_200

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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    """ 重新探测连接的管理级别

     租户管理员。保存管理凭据、管理地址、`external_scope_ref` 或管理级别时会自动探测；本接口在后端一侧修复后（例如重新启用用户）手动再探测一次。
    经 Gateway 的内部端点用管理凭据读取凭据所属的后端身份（New API `GET /api/user/self`，只取用户 ID、用户名与角色），与 `external_scope_ref`
    比对，写入 `management_result`、`management_identity`（用户 ID）与 `management_checked_at`；只有 `ok`
    时连接具备申请的级别。探测成功会
    解除该凭据之前因 401 / 403 产生的熔断。写审计 `checkModelGatewayProviderManagement`（参数只有级别与结果）。连接没有申请级别时为
    `INVALID_STATE`；部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`（结果不变）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、
    `INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProvider]]
     """


    kwargs = _get_kwargs(
        provider=provider,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    """ 重新探测连接的管理级别

     租户管理员。保存管理凭据、管理地址、`external_scope_ref` 或管理级别时会自动探测；本接口在后端一侧修复后（例如重新启用用户）手动再探测一次。
    经 Gateway 的内部端点用管理凭据读取凭据所属的后端身份（New API `GET /api/user/self`，只取用户 ID、用户名与角色），与 `external_scope_ref`
    比对，写入 `management_result`、`management_identity`（用户 ID）与 `management_checked_at`；只有 `ok`
    时连接具备申请的级别。探测成功会
    解除该凭据之前因 401 / 403 产生的熔断。写审计 `checkModelGatewayProviderManagement`（参数只有级别与结果）。连接没有申请级别时为
    `INVALID_STATE`；部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`（结果不变）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、
    `INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProvider]
     """


    return sync_detailed(
        provider=provider,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    """ 重新探测连接的管理级别

     租户管理员。保存管理凭据、管理地址、`external_scope_ref` 或管理级别时会自动探测；本接口在后端一侧修复后（例如重新启用用户）手动再探测一次。
    经 Gateway 的内部端点用管理凭据读取凭据所属的后端身份（New API `GET /api/user/self`，只取用户 ID、用户名与角色），与 `external_scope_ref`
    比对，写入 `management_result`、`management_identity`（用户 ID）与 `management_checked_at`；只有 `ok`
    时连接具备申请的级别。探测成功会
    解除该凭据之前因 401 / 403 产生的熔断。写审计 `checkModelGatewayProviderManagement`（参数只有级别与结果）。连接没有申请级别时为
    `INVALID_STATE`；部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`（结果不变）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、
    `INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProvider]]
     """


    kwargs = _get_kwargs(
        provider=provider,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    """ 重新探测连接的管理级别

     租户管理员。保存管理凭据、管理地址、`external_scope_ref` 或管理级别时会自动探测；本接口在后端一侧修复后（例如重新启用用户）手动再探测一次。
    经 Gateway 的内部端点用管理凭据读取凭据所属的后端身份（New API `GET /api/user/self`，只取用户 ID、用户名与角色），与 `external_scope_ref`
    比对，写入 `management_result`、`management_identity`（用户 ID）与 `management_checked_at`；只有 `ok`
    时连接具备申请的级别。探测成功会
    解除该凭据之前因 401 / 403 产生的熔断。写审计 `checkModelGatewayProviderManagement`（参数只有级别与结果）。连接没有申请级别时为
    `INVALID_STATE`；部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`（结果不变）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、
    `INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProvider]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
