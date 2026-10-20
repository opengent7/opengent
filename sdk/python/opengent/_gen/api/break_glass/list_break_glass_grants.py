from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_break_glass_grants_kind import ListBreakGlassGrantsKind
from ...models.list_break_glass_grants_response_200 import (
    ListBreakGlassGrantsResponse200,
)
from ...models.list_break_glass_grants_status import ListBreakGlassGrantsStatus
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    instance_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListBreakGlassGrantsStatus] = UNSET,
    kind: Union[Unset, ListBreakGlassGrantsKind] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["instance_id"] = instance_id

    json_status: Union[Unset, str] = UNSET
    if not isinstance(status, Unset):
        json_status = status.value

    params["status"] = json_status

    json_kind: Union[Unset, str] = UNSET
    if not isinstance(kind, Unset):
        json_kind = kind.value

    params["kind"] = json_kind

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/break-glass-grants",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListBreakGlassGrantsResponse200]]:
    if response.status_code == 200:
        response_200 = ListBreakGlassGrantsResponse200.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListBreakGlassGrantsResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListBreakGlassGrantsStatus] = UNSET,
    kind: Union[Unset, ListBreakGlassGrantsKind] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListBreakGlassGrantsResponse200]]:
    """ 受控访问授权列表

     申请人看到自己的申请，实例所有者看到自己实例上的授权，项目管理员看到所管理项目中的授权，租户管理员看到全部。
    按创建时间倒序。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        status (Union[Unset, ListBreakGlassGrantsStatus]):
        kind (Union[Unset, ListBreakGlassGrantsKind]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListBreakGlassGrantsResponse200]]
     """


    kwargs = _get_kwargs(
        instance_id=instance_id,
status=status,
kind=kind,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListBreakGlassGrantsStatus] = UNSET,
    kind: Union[Unset, ListBreakGlassGrantsKind] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListBreakGlassGrantsResponse200]]:
    """ 受控访问授权列表

     申请人看到自己的申请，实例所有者看到自己实例上的授权，项目管理员看到所管理项目中的授权，租户管理员看到全部。
    按创建时间倒序。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        status (Union[Unset, ListBreakGlassGrantsStatus]):
        kind (Union[Unset, ListBreakGlassGrantsKind]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListBreakGlassGrantsResponse200]
     """


    return sync_detailed(
        client=client,
instance_id=instance_id,
status=status,
kind=kind,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListBreakGlassGrantsStatus] = UNSET,
    kind: Union[Unset, ListBreakGlassGrantsKind] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListBreakGlassGrantsResponse200]]:
    """ 受控访问授权列表

     申请人看到自己的申请，实例所有者看到自己实例上的授权，项目管理员看到所管理项目中的授权，租户管理员看到全部。
    按创建时间倒序。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        status (Union[Unset, ListBreakGlassGrantsStatus]):
        kind (Union[Unset, ListBreakGlassGrantsKind]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListBreakGlassGrantsResponse200]]
     """


    kwargs = _get_kwargs(
        instance_id=instance_id,
status=status,
kind=kind,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListBreakGlassGrantsStatus] = UNSET,
    kind: Union[Unset, ListBreakGlassGrantsKind] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListBreakGlassGrantsResponse200]]:
    """ 受控访问授权列表

     申请人看到自己的申请，实例所有者看到自己实例上的授权，项目管理员看到所管理项目中的授权，租户管理员看到全部。
    按创建时间倒序。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        status (Union[Unset, ListBreakGlassGrantsStatus]):
        kind (Union[Unset, ListBreakGlassGrantsKind]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListBreakGlassGrantsResponse200]
     """


    return (await asyncio_detailed(
        client=client,
instance_id=instance_id,
status=status,
kind=kind,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
