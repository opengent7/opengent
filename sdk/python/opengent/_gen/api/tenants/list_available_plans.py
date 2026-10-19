from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_available_plans_response_200 import ListAvailablePlansResponse200
from ...types import UNSET, Response


def _get_kwargs(
    tenant: str,

) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenants/{tenant}/available-plans".format(tenant=tenant,),
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListAvailablePlansResponse200]]:
    if response.status_code == 200:
        response_200 = ListAvailablePlansResponse200.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListAvailablePlansResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, ListAvailablePlansResponse200]]:
    """ 可自选的套餐

     租户管理员。返回标记为自助的套餐。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListAvailablePlansResponse200]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, ListAvailablePlansResponse200]]:
    """ 可自选的套餐

     租户管理员。返回标记为自助的套餐。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListAvailablePlansResponse200]
     """


    return sync_detailed(
        tenant=tenant,
client=client,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, ListAvailablePlansResponse200]]:
    """ 可自选的套餐

     租户管理员。返回标记为自助的套餐。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListAvailablePlansResponse200]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, ListAvailablePlansResponse200]]:
    """ 可自选的套餐

     租户管理员。返回标记为自助的套餐。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListAvailablePlansResponse200]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,

    )).parsed
