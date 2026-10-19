from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_runtime_verifications_response_200 import (
    ListRuntimeVerificationsResponse200,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    runtime_version: str,
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/runtimes/{runtime_version}/verifications".format(runtime_version=runtime_version,),
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListRuntimeVerificationsResponse200]]:
    if response.status_code == 200:
        response_200 = ListRuntimeVerificationsResponse200.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListRuntimeVerificationsResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ListRuntimeVerificationsResponse200]]:
    """ 查询 Runtime 验证报告

     超级管理员；最新优先，游标分页。错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListRuntimeVerificationsResponse200]]
     """


    kwargs = _get_kwargs(
        runtime_version=runtime_version,
page_size=page_size,
page_token=page_token,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ListRuntimeVerificationsResponse200]]:
    """ 查询 Runtime 验证报告

     超级管理员；最新优先，游标分页。错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListRuntimeVerificationsResponse200]
     """


    return sync_detailed(
        runtime_version=runtime_version,
client=client,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ListRuntimeVerificationsResponse200]]:
    """ 查询 Runtime 验证报告

     超级管理员；最新优先，游标分页。错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListRuntimeVerificationsResponse200]]
     """


    kwargs = _get_kwargs(
        runtime_version=runtime_version,
page_size=page_size,
page_token=page_token,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    runtime_version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ListRuntimeVerificationsResponse200]]:
    """ 查询 Runtime 验证报告

     超级管理员；最新优先，游标分页。错误码：`INVALID_ARGUMENT`、`NOT_FOUND`、`PERMISSION_DENIED`。

    Args:
        runtime_version (str):  Example: rt-1.0.0.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListRuntimeVerificationsResponse200]
     """


    return (await asyncio_detailed(
        runtime_version=runtime_version,
client=client,
page_size=page_size,
page_token=page_token,

    )).parsed
