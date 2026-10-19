from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.member_quota import MemberQuota
from ...types import UNSET, Response


def _get_kwargs(
    tenant: str,
    user: str,

) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenants/{tenant}/members/{user}/quota".format(tenant=tenant,user=user,),
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, MemberQuota]]:
    if response.status_code == 200:
        response_200 = MemberQuota.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, MemberQuota]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, MemberQuota]]:
    """ 成员配额

     租户管理员，或成员本人。`override` 为单独设置的部分，`effective` 为生效值（套餐默认值 < 成员默认配额 <
    单独设置）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, MemberQuota]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
user=user,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, MemberQuota]]:
    """ 成员配额

     租户管理员，或成员本人。`override` 为单独设置的部分，`effective` 为生效值（套餐默认值 < 成员默认配额 <
    单独设置）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, MemberQuota]
     """


    return sync_detailed(
        tenant=tenant,
user=user,
client=client,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, MemberQuota]]:
    """ 成员配额

     租户管理员，或成员本人。`override` 为单独设置的部分，`effective` 为生效值（套餐默认值 < 成员默认配额 <
    单独设置）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, MemberQuota]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
user=user,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, MemberQuota]]:
    """ 成员配额

     租户管理员，或成员本人。`override` 为单独设置的部分，`effective` 为生效值（套餐默认值 < 成员默认配额 <
    单独设置）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, MemberQuota]
     """


    return (await asyncio_detailed(
        tenant=tenant,
user=user,
client=client,

    )).parsed
