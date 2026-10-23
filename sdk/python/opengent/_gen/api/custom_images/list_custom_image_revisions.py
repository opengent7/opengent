from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_revision_list import CustomImageRevisionList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    custom_image: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/custom-images/{custom_image}/revisions".format(custom_image=custom_image,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageRevisionList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageRevisionList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageRevisionList, ErrorBody]]:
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
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageRevisionList, ErrorBody]]:
    """ 自定义镜像的修订

     新的在前，含规范与渲染出的 Dockerfile。租户管理员与能管理该镜像的项目管理员可见；项目管理员可以只读查看对其项目可用的
    租户公用镜像的修订。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageRevisionList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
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
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageRevisionList, ErrorBody]]:
    """ 自定义镜像的修订

     新的在前，含规范与渲染出的 Dockerfile。租户管理员与能管理该镜像的项目管理员可见；项目管理员可以只读查看对其项目可用的
    租户公用镜像的修订。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageRevisionList, ErrorBody]
     """


    return sync_detailed(
        custom_image=custom_image,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageRevisionList, ErrorBody]]:
    """ 自定义镜像的修订

     新的在前，含规范与渲染出的 Dockerfile。租户管理员与能管理该镜像的项目管理员可见；项目管理员可以只读查看对其项目可用的
    租户公用镜像的修订。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageRevisionList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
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
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageRevisionList, ErrorBody]]:
    """ 自定义镜像的修订

     新的在前，含规范与渲染出的 Dockerfile。租户管理员与能管理该镜像的项目管理员可见；项目管理员可以只读查看对其项目可用的
    租户公用镜像的修订。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageRevisionList, ErrorBody]
     """


    return (await asyncio_detailed(
        custom_image=custom_image,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
