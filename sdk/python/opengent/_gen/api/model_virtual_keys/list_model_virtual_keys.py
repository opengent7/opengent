from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_virtual_key_list import ModelVirtualKeyList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token

    params["project_id"] = project_id

    params["user_id"] = user_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/virtual-keys",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelVirtualKeyList]]:
    if response.status_code == 200:
        response_200 = ModelVirtualKeyList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelVirtualKeyList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelVirtualKeyList]]:
    """ 本租户的模型 API Key（虚拟 Key）

     租户管理员。本租户全部成员与服务账号的虚拟 Key（新的在前，游标分页），可按项目与成员筛选；不返回令牌与哈希。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelVirtualKeyList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
project_id=project_id,
user_id=user_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelVirtualKeyList]]:
    """ 本租户的模型 API Key（虚拟 Key）

     租户管理员。本租户全部成员与服务账号的虚拟 Key（新的在前，游标分页），可按项目与成员筛选；不返回令牌与哈希。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelVirtualKeyList]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
project_id=project_id,
user_id=user_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelVirtualKeyList]]:
    """ 本租户的模型 API Key（虚拟 Key）

     租户管理员。本租户全部成员与服务账号的虚拟 Key（新的在前，游标分页），可按项目与成员筛选；不返回令牌与哈希。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelVirtualKeyList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
project_id=project_id,
user_id=user_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelVirtualKeyList]]:
    """ 本租户的模型 API Key（虚拟 Key）

     租户管理员。本租户全部成员与服务账号的虚拟 Key（新的在前，游标分页），可按项目与成员筛选；不返回令牌与哈希。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelVirtualKeyList]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
project_id=project_id,
user_id=user_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
