from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.project_image_list import ProjectImageList
from ...types import UNSET, Response


def _get_kwargs(
    project: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/projects/{project}/images".format(project=project,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ProjectImageList]]:
    if response.status_code == 200:
        response_200 = ProjectImageList.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ProjectImageList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ProjectImageList]]:
    """ 项目可选的镜像

     项目成员可见（plan-custom-images.md 3.2）：本项目可选的自定义镜像（已发布、未弃用的租户公用镜像——可用项目为空或包含
    本项目——与本项目的项目自用镜像），配置的项目默认与租户默认镜像，以及不显式选择时实际使用的镜像
    （`effective_default`，省略 `custom_image_id` 表示平台标准镜像）。`can_choose` 表示调用者能否显式选择；`can_choose_standard`
    表示能否显式选择平台标准镜像（`createInstance` 的 `use_standard_image`）。
    错误码：`NOT_FOUND`（项目不可见）。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ProjectImageList]]
     """


    kwargs = _get_kwargs(
        project=project,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ProjectImageList]]:
    """ 项目可选的镜像

     项目成员可见（plan-custom-images.md 3.2）：本项目可选的自定义镜像（已发布、未弃用的租户公用镜像——可用项目为空或包含
    本项目——与本项目的项目自用镜像），配置的项目默认与租户默认镜像，以及不显式选择时实际使用的镜像
    （`effective_default`，省略 `custom_image_id` 表示平台标准镜像）。`can_choose` 表示调用者能否显式选择；`can_choose_standard`
    表示能否显式选择平台标准镜像（`createInstance` 的 `use_standard_image`）。
    错误码：`NOT_FOUND`（项目不可见）。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ProjectImageList]
     """


    return sync_detailed(
        project=project,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ProjectImageList]]:
    """ 项目可选的镜像

     项目成员可见（plan-custom-images.md 3.2）：本项目可选的自定义镜像（已发布、未弃用的租户公用镜像——可用项目为空或包含
    本项目——与本项目的项目自用镜像），配置的项目默认与租户默认镜像，以及不显式选择时实际使用的镜像
    （`effective_default`，省略 `custom_image_id` 表示平台标准镜像）。`can_choose` 表示调用者能否显式选择；`can_choose_standard`
    表示能否显式选择平台标准镜像（`createInstance` 的 `use_standard_image`）。
    错误码：`NOT_FOUND`（项目不可见）。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ProjectImageList]]
     """


    kwargs = _get_kwargs(
        project=project,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ProjectImageList]]:
    """ 项目可选的镜像

     项目成员可见（plan-custom-images.md 3.2）：本项目可选的自定义镜像（已发布、未弃用的租户公用镜像——可用项目为空或包含
    本项目——与本项目的项目自用镜像），配置的项目默认与租户默认镜像，以及不显式选择时实际使用的镜像
    （`effective_default`，省略 `custom_image_id` 表示平台标准镜像）。`can_choose` 表示调用者能否显式选择；`can_choose_standard`
    表示能否显式选择平台标准镜像（`createInstance` 的 `use_standard_image`）。
    错误码：`NOT_FOUND`（项目不可见）。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ProjectImageList]
     """


    return (await asyncio_detailed(
        project=project,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
