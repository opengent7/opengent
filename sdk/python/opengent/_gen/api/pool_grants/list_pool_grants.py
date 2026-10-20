from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.pool_grant_list import PoolGrantList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    target_id: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["target_id"] = target_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/pool-grants",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, PoolGrantList]]:
    if response.status_code == 200:
        response_200 = PoolGrantList.from_dict(response.json())



        return response_200

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, PoolGrantList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    target_id: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, PoolGrantList]]:
    """ 列出平台资源池分配

     超级管理员。资源池机器在保留的系统租户 `platform-pool` 中接入与维护（机器接口的 `X-OpenGent-Tenant` 头取 `platform-
    pool`），这里管理它们分配给哪些租户或套餐。错误码：`PERMISSION_DENIED`。

    Args:
        target_id (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PoolGrantList]]
     """


    kwargs = _get_kwargs(
        target_id=target_id,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    target_id: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, PoolGrantList]]:
    """ 列出平台资源池分配

     超级管理员。资源池机器在保留的系统租户 `platform-pool` 中接入与维护（机器接口的 `X-OpenGent-Tenant` 头取 `platform-
    pool`），这里管理它们分配给哪些租户或套餐。错误码：`PERMISSION_DENIED`。

    Args:
        target_id (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PoolGrantList]
     """


    return sync_detailed(
        client=client,
target_id=target_id,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    target_id: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, PoolGrantList]]:
    """ 列出平台资源池分配

     超级管理员。资源池机器在保留的系统租户 `platform-pool` 中接入与维护（机器接口的 `X-OpenGent-Tenant` 头取 `platform-
    pool`），这里管理它们分配给哪些租户或套餐。错误码：`PERMISSION_DENIED`。

    Args:
        target_id (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PoolGrantList]]
     """


    kwargs = _get_kwargs(
        target_id=target_id,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    target_id: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, PoolGrantList]]:
    """ 列出平台资源池分配

     超级管理员。资源池机器在保留的系统租户 `platform-pool` 中接入与维护（机器接口的 `X-OpenGent-Tenant` 头取 `platform-
    pool`），这里管理它们分配给哪些租户或套餐。错误码：`PERMISSION_DENIED`。

    Args:
        target_id (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PoolGrantList]
     """


    return (await asyncio_detailed(
        client=client,
target_id=target_id,

    )).parsed
