from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.secret import Secret
from ...models.update_secret_request import UpdateSecretRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    secret: str,
    *,
    body: UpdateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/secrets/{secret}".format(secret=secret,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Secret]]:
    if response.status_code == 200:
        response_200 = Secret.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Secret]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    secret: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Secret]]:
    """ 修改或轮换密钥

     权限同新建。省略的字段不修改；提供 `value` 即轮换（只能替换，不能读取）。作用域与类型不能修改。运行中的实例在重启后
    使用新值（需求文档 §6.5：P0
    要求重启生效）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。
    仍被 Agent 插件引用的密钥必须对全部项目开放，不能收窄 `allowed_project_ids`；违反时返回 `CONFLICT`。

    Args:
        secret (str):  Example: sec_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Secret]]
     """


    kwargs = _get_kwargs(
        secret=secret,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    secret: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Secret]]:
    """ 修改或轮换密钥

     权限同新建。省略的字段不修改；提供 `value` 即轮换（只能替换，不能读取）。作用域与类型不能修改。运行中的实例在重启后
    使用新值（需求文档 §6.5：P0
    要求重启生效）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。
    仍被 Agent 插件引用的密钥必须对全部项目开放，不能收窄 `allowed_project_ids`；违反时返回 `CONFLICT`。

    Args:
        secret (str):  Example: sec_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Secret]
     """


    return sync_detailed(
        secret=secret,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    secret: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Secret]]:
    """ 修改或轮换密钥

     权限同新建。省略的字段不修改；提供 `value` 即轮换（只能替换，不能读取）。作用域与类型不能修改。运行中的实例在重启后
    使用新值（需求文档 §6.5：P0
    要求重启生效）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。
    仍被 Agent 插件引用的密钥必须对全部项目开放，不能收窄 `allowed_project_ids`；违反时返回 `CONFLICT`。

    Args:
        secret (str):  Example: sec_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Secret]]
     """


    kwargs = _get_kwargs(
        secret=secret,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    secret: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSecretRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Secret]]:
    """ 修改或轮换密钥

     权限同新建。省略的字段不修改；提供 `value` 即轮换（只能替换，不能读取）。作用域与类型不能修改。运行中的实例在重启后
    使用新值（需求文档 §6.5：P0
    要求重启生效）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。
    仍被 Agent 插件引用的密钥必须对全部项目开放，不能收窄 `allowed_project_ids`；违反时返回 `CONFLICT`。

    Args:
        secret (str):  Example: sec_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSecretRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Secret]
     """


    return (await asyncio_detailed(
        secret=secret,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
