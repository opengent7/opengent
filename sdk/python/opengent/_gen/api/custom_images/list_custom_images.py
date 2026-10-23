from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_list import CustomImageList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/custom-images",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageList, ErrorBody]]:
    """ 自定义镜像列表

     自定义镜像（PRD §9.6，D-081）。租户管理员看到全部镜像；项目管理员看到对其项目可用的租户公用镜像（只读）与所管理项目的
    项目自用镜像；项目成员只看到已发布、未弃用且对所在项目可用的镜像。`project_id` 只返回该项目可用的镜像（租户公用且可用项目
    包含该项目，或该项目的项目自用镜像）。错误码：`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageList, ErrorBody]]:
    """ 自定义镜像列表

     自定义镜像（PRD §9.6，D-081）。租户管理员看到全部镜像；项目管理员看到对其项目可用的租户公用镜像（只读）与所管理项目的
    项目自用镜像；项目成员只看到已发布、未弃用且对所在项目可用的镜像。`project_id` 只返回该项目可用的镜像（租户公用且可用项目
    包含该项目，或该项目的项目自用镜像）。错误码：`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageList, ErrorBody]
     """


    return sync_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageList, ErrorBody]]:
    """ 自定义镜像列表

     自定义镜像（PRD §9.6，D-081）。租户管理员看到全部镜像；项目管理员看到对其项目可用的租户公用镜像（只读）与所管理项目的
    项目自用镜像；项目成员只看到已发布、未弃用且对所在项目可用的镜像。`project_id` 只返回该项目可用的镜像（租户公用且可用项目
    包含该项目，或该项目的项目自用镜像）。错误码：`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageList, ErrorBody]]:
    """ 自定义镜像列表

     自定义镜像（PRD §9.6，D-081）。租户管理员看到全部镜像；项目管理员看到对其项目可用的租户公用镜像（只读）与所管理项目的
    项目自用镜像；项目成员只看到已发布、未弃用且对所在项目可用的镜像。`project_id` 只返回该项目可用的镜像（租户公用且可用项目
    包含该项目，或该项目的项目自用镜像）。错误码：`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
