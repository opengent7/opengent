from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_runtime_request import CreateRuntimeRequest
from ...models.error_body import ErrorBody
from ...models.runtime_version import RuntimeVersion
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateRuntimeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/runtimes",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RuntimeVersion]]:
    if response.status_code == 201:
        response_201 = RuntimeVersion.from_dict(response.json())



        return response_201

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RuntimeVersion]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateRuntimeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeVersion]]:
    """ 登记 Runtime 版本

     超级管理员，新版本状态为 `testing`。镜像必须固定 digest（需求文档 §9.6）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（版本号已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateRuntimeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeVersion]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateRuntimeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeVersion]]:
    """ 登记 Runtime 版本

     超级管理员，新版本状态为 `testing`。镜像必须固定 digest（需求文档 §9.6）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（版本号已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateRuntimeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeVersion]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateRuntimeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RuntimeVersion]]:
    """ 登记 Runtime 版本

     超级管理员，新版本状态为 `testing`。镜像必须固定 digest（需求文档 §9.6）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（版本号已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateRuntimeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RuntimeVersion]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateRuntimeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RuntimeVersion]]:
    """ 登记 Runtime 版本

     超级管理员，新版本状态为 `testing`。镜像必须固定 digest（需求文档 §9.6）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（版本号已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateRuntimeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RuntimeVersion]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
