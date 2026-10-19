from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    asset: str,

) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/brand-assets/{asset}".format(asset=asset,),
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[ErrorBody]:
    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[ErrorBody]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    asset: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[ErrorBody]:
    """ 读取品牌素材

     公开、不可变（内容变化时 ID 也会变化），可长期缓存。错误码：`NOT_FOUND`。

    Args:
        asset (str):  Example: ast_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorBody]
     """


    kwargs = _get_kwargs(
        asset=asset,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    asset: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[ErrorBody]:
    """ 读取品牌素材

     公开、不可变（内容变化时 ID 也会变化），可长期缓存。错误码：`NOT_FOUND`。

    Args:
        asset (str):  Example: ast_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorBody
     """


    return sync_detailed(
        asset=asset,
client=client,

    ).parsed

async def asyncio_detailed(
    asset: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[ErrorBody]:
    """ 读取品牌素材

     公开、不可变（内容变化时 ID 也会变化），可长期缓存。错误码：`NOT_FOUND`。

    Args:
        asset (str):  Example: ast_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorBody]
     """


    kwargs = _get_kwargs(
        asset=asset,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    asset: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[ErrorBody]:
    """ 读取品牌素材

     公开、不可变（内容变化时 ID 也会变化），可长期缓存。错误码：`NOT_FOUND`。

    Args:
        asset (str):  Example: ast_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorBody
     """


    return (await asyncio_detailed(
        asset=asset,
client=client,

    )).parsed
