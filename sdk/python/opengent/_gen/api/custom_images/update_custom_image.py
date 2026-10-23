from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image import CustomImage
from ...models.error_body import ErrorBody
from ...models.update_custom_image_request import UpdateCustomImageRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    custom_image: str,
    *,
    body: UpdateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/custom-images/{custom_image}".format(custom_image=custom_image,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImage, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImage.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImage, ErrorBody]]:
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
    body: UpdateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImage, ErrorBody]]:
    """ 修改自定义镜像

     修改名称、描述、可用项目（只用于租户公用镜像，整体替换）、是否随 Runtime 自动重建与在线验证设置（验证项目与所有者：
    所有者必须是该项目的成员；项目自用镜像的验证项目只能是它自己的项目）。规范的修改通过新修订完成。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImage, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
body=body,
idempotency_key=idempotency_key,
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
    body: UpdateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImage, ErrorBody]]:
    """ 修改自定义镜像

     修改名称、描述、可用项目（只用于租户公用镜像，整体替换）、是否随 Runtime 自动重建与在线验证设置（验证项目与所有者：
    所有者必须是该项目的成员；项目自用镜像的验证项目只能是它自己的项目）。规范的修改通过新修订完成。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImage, ErrorBody]
     """


    return sync_detailed(
        custom_image=custom_image,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImage, ErrorBody]]:
    """ 修改自定义镜像

     修改名称、描述、可用项目（只用于租户公用镜像，整体替换）、是否随 Runtime 自动重建与在线验证设置（验证项目与所有者：
    所有者必须是该项目的成员；项目自用镜像的验证项目只能是它自己的项目）。规范的修改通过新修订完成。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImage, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
body=body,
idempotency_key=idempotency_key,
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
    body: UpdateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImage, ErrorBody]]:
    """ 修改自定义镜像

     修改名称、描述、可用项目（只用于租户公用镜像，整体替换）、是否随 Runtime 自动重建与在线验证设置（验证项目与所有者：
    所有者必须是该项目的成员；项目自用镜像的验证项目只能是它自己的项目）。规范的修改通过新修订完成。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImage, ErrorBody]
     """


    return (await asyncio_detailed(
        custom_image=custom_image,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
