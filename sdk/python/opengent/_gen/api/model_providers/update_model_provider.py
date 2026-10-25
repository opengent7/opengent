from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_provider import ModelProvider
from ...models.update_model_provider_request import UpdateModelProviderRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    body: UpdateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/model-providers/{provider}".format(provider=provider,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelProvider]]:
    if response.status_code == 200:
        response_200 = ModelProvider.from_dict(response.json())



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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelProvider]]:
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
    body: UpdateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProvider]]:
    """ 修改模型供应商

     租户管理员。省略的字段不修改；`api_key` 轮换引用的密钥（只能替换，不能读取）。改为 `credential_mode=direct` 时要求租户安全策略允许直接注入。`base_url` 的
    地址规则同新建（`ADDRESS_NOT_ALLOWED`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_A
    LLOWED`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelProviderRequest): `api_key` 轮换当前引用的密钥；`secret_id` 改为引用另一个租户级 `api_key` 密钥

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProvider]]
     """


    kwargs = _get_kwargs(
        provider=provider,
body=body,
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
    body: UpdateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelProvider]]:
    """ 修改模型供应商

     租户管理员。省略的字段不修改；`api_key` 轮换引用的密钥（只能替换，不能读取）。改为 `credential_mode=direct` 时要求租户安全策略允许直接注入。`base_url` 的
    地址规则同新建（`ADDRESS_NOT_ALLOWED`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_A
    LLOWED`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelProviderRequest): `api_key` 轮换当前引用的密钥；`secret_id` 改为引用另一个租户级 `api_key` 密钥

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProvider]
     """


    return sync_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProvider]]:
    """ 修改模型供应商

     租户管理员。省略的字段不修改；`api_key` 轮换引用的密钥（只能替换，不能读取）。改为 `credential_mode=direct` 时要求租户安全策略允许直接注入。`base_url` 的
    地址规则同新建（`ADDRESS_NOT_ALLOWED`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_A
    LLOWED`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelProviderRequest): `api_key` 轮换当前引用的密钥；`secret_id` 改为引用另一个租户级 `api_key` 密钥

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProvider]]
     """


    kwargs = _get_kwargs(
        provider=provider,
body=body,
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
    body: UpdateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelProvider]]:
    """ 修改模型供应商

     租户管理员。省略的字段不修改；`api_key` 轮换引用的密钥（只能替换，不能读取）。改为 `credential_mode=direct` 时要求租户安全策略允许直接注入。`base_url` 的
    地址规则同新建（`ADDRESS_NOT_ALLOWED`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_A
    LLOWED`、`INVALID_STATE`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelProviderRequest): `api_key` 轮换当前引用的密钥；`secret_id` 改为引用另一个租户级 `api_key` 密钥

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProvider]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
