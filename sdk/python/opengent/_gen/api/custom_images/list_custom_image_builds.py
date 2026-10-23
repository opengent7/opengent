from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_build_list import CustomImageBuildList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    custom_image: str,
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/custom-images/{custom_image}/builds".format(custom_image=custom_image,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageBuildList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageBuildList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageBuildList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuildList, ErrorBody]]:
    """ 自定义镜像的构建

     新的在前，游标分页。只有能管理该镜像的角色可见（租户管理员；项目自用镜像所在项目的项目管理员）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuildList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuildList, ErrorBody]]:
    """ 自定义镜像的构建

     新的在前，游标分页。只有能管理该镜像的角色可见（租户管理员；项目自用镜像所在项目的项目管理员）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuildList, ErrorBody]
     """


    return sync_detailed(
        custom_image=custom_image,
client=client,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuildList, ErrorBody]]:
    """ 自定义镜像的构建

     新的在前，游标分页。只有能管理该镜像的角色可见（租户管理员；项目自用镜像所在项目的项目管理员）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuildList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuildList, ErrorBody]]:
    """ 自定义镜像的构建

     新的在前，游标分页。只有能管理该镜像的角色可见（租户管理员；项目自用镜像所在项目的项目管理员）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuildList, ErrorBody]
     """


    return (await asyncio_detailed(
        custom_image=custom_image,
client=client,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
