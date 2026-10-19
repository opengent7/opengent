from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.capability_assignment_list import CapabilityAssignmentList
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
        "url": "/capability-assignments",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CapabilityAssignmentList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CapabilityAssignmentList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CapabilityAssignmentList, ErrorBody]]:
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

) -> Response[Union[CapabilityAssignmentList, ErrorBody]]:
    """ 下发方式

     不指定 `project_id` 时返回租户公用条目在租户层的下发方式（租户管理员）；指定时返回该项目可见的全部条目与租户层、项目层、
    生效的下发方式（租户管理员或该项目的项目管理员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CapabilityAssignmentList, ErrorBody]]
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

) -> Optional[Union[CapabilityAssignmentList, ErrorBody]]:
    """ 下发方式

     不指定 `project_id` 时返回租户公用条目在租户层的下发方式（租户管理员）；指定时返回该项目可见的全部条目与租户层、项目层、
    生效的下发方式（租户管理员或该项目的项目管理员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CapabilityAssignmentList, ErrorBody]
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

) -> Response[Union[CapabilityAssignmentList, ErrorBody]]:
    """ 下发方式

     不指定 `project_id` 时返回租户公用条目在租户层的下发方式（租户管理员）；指定时返回该项目可见的全部条目与租户层、项目层、
    生效的下发方式（租户管理员或该项目的项目管理员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CapabilityAssignmentList, ErrorBody]]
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

) -> Optional[Union[CapabilityAssignmentList, ErrorBody]]:
    """ 下发方式

     不指定 `project_id` 时返回租户公用条目在租户层的下发方式（租户管理员）；指定时返回该项目可见的全部条目与租户层、项目层、
    生效的下发方式（租户管理员或该项目的项目管理员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CapabilityAssignmentList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
