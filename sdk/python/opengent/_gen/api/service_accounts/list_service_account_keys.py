from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_service_account_keys_response_200 import (
    ListServiceAccountKeysResponse200,
)
from ...types import UNSET, Response


def _get_kwargs(
    service_account: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/service-accounts/{service_account}/keys".format(service_account=service_account,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListServiceAccountKeysResponse200]]:
    if response.status_code == 200:
        response_200 = ListServiceAccountKeysResponse200.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListServiceAccountKeysResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListServiceAccountKeysResponse200]]:
    """ 服务账号的 API Key 列表

     租户管理员。只返回有效（未吊销、未过期）的 Key，不含 Key 本身。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListServiceAccountKeysResponse200]]
     """


    kwargs = _get_kwargs(
        service_account=service_account,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListServiceAccountKeysResponse200]]:
    """ 服务账号的 API Key 列表

     租户管理员。只返回有效（未吊销、未过期）的 Key，不含 Key 本身。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListServiceAccountKeysResponse200]
     """


    return sync_detailed(
        service_account=service_account,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListServiceAccountKeysResponse200]]:
    """ 服务账号的 API Key 列表

     租户管理员。只返回有效（未吊销、未过期）的 Key，不含 Key 本身。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListServiceAccountKeysResponse200]]
     """


    kwargs = _get_kwargs(
        service_account=service_account,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListServiceAccountKeysResponse200]]:
    """ 服务账号的 API Key 列表

     租户管理员。只返回有效（未吊销、未过期）的 Key，不含 Key 本身。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListServiceAccountKeysResponse200]
     """


    return (await asyncio_detailed(
        service_account=service_account,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
