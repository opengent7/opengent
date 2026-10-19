from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connect_response import ConnectResponse
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    grant: str,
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
        "url": "/break-glass-grants/{grant}:connect".format(grant=grant,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ConnectResponse, ErrorBody]]:
    if response.status_code == 200:
        response_200 = ConnectResponse.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ConnectResponse, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ConnectResponse, ErrorBody]]:
    """ 以受控访问连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    申请人在授权生效期间调用，返回与 `connectInstance` 相同的连接信息；配对凭据只含 `orchestration:read`
    （申请包含文件时另加 `filesystem:read`），不能操作实例。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是申请人）、`INVALID_STATE`（授权未生效或已结束）、`INSTANCE_WAKING`、
    `INSTANCE_STOPPED`、`INSTANCE_UNAVAILABLE`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ConnectResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        grant=grant,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ConnectResponse, ErrorBody]]:
    """ 以受控访问连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    申请人在授权生效期间调用，返回与 `connectInstance` 相同的连接信息；配对凭据只含 `orchestration:read`
    （申请包含文件时另加 `filesystem:read`），不能操作实例。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是申请人）、`INVALID_STATE`（授权未生效或已结束）、`INSTANCE_WAKING`、
    `INSTANCE_STOPPED`、`INSTANCE_UNAVAILABLE`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ConnectResponse, ErrorBody]
     """


    return sync_detailed(
        grant=grant,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ConnectResponse, ErrorBody]]:
    """ 以受控访问连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    申请人在授权生效期间调用，返回与 `connectInstance` 相同的连接信息；配对凭据只含 `orchestration:read`
    （申请包含文件时另加 `filesystem:read`），不能操作实例。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是申请人）、`INVALID_STATE`（授权未生效或已结束）、`INSTANCE_WAKING`、
    `INSTANCE_STOPPED`、`INSTANCE_UNAVAILABLE`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ConnectResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        grant=grant,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ConnectResponse, ErrorBody]]:
    """ 以受控访问连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    申请人在授权生效期间调用，返回与 `connectInstance` 相同的连接信息；配对凭据只含 `orchestration:read`
    （申请包含文件时另加 `filesystem:read`），不能操作实例。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是申请人）、`INVALID_STATE`（授权未生效或已结束）、`INSTANCE_WAKING`、
    `INSTANCE_STOPPED`、`INSTANCE_UNAVAILABLE`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ConnectResponse, ErrorBody]
     """


    return (await asyncio_detailed(
        grant=grant,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
