from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_project_members_response_200 import ListProjectMembersResponse200
from ...types import UNSET, Response, Unset


def _get_kwargs(
    project: str,
    *,
    q: Union[Unset, str] = UNSET,
    user_id: Union[Unset, list[str]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["q"] = q

    json_user_id: Union[Unset, list[str]] = UNSET
    if not isinstance(user_id, Unset):
        json_user_id = user_id


    params["user_id"] = json_user_id

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/projects/{project}/members".format(project=project,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListProjectMembersResponse200]]:
    if response.status_code == 200:
        response_200 = ListProjectMembersResponse200.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListProjectMembersResponse200]]:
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
    q: Union[Unset, str] = UNSET,
    user_id: Union[Unset, list[str]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListProjectMembersResponse200]]:
    """ 项目成员列表

     能看到该项目的人都可以查看；`q` 按邮箱或姓名搜索，`user_id`（可重复）只返回这些成员，按加入时间游标分页。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        user_id (Union[Unset, list[str]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListProjectMembersResponse200]]
     """


    kwargs = _get_kwargs(
        project=project,
q=q,
user_id=user_id,
page_size=page_size,
page_token=page_token,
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
    q: Union[Unset, str] = UNSET,
    user_id: Union[Unset, list[str]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListProjectMembersResponse200]]:
    """ 项目成员列表

     能看到该项目的人都可以查看；`q` 按邮箱或姓名搜索，`user_id`（可重复）只返回这些成员，按加入时间游标分页。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        user_id (Union[Unset, list[str]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListProjectMembersResponse200]
     """


    return sync_detailed(
        project=project,
client=client,
q=q,
user_id=user_id,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    user_id: Union[Unset, list[str]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListProjectMembersResponse200]]:
    """ 项目成员列表

     能看到该项目的人都可以查看；`q` 按邮箱或姓名搜索，`user_id`（可重复）只返回这些成员，按加入时间游标分页。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        user_id (Union[Unset, list[str]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListProjectMembersResponse200]]
     """


    kwargs = _get_kwargs(
        project=project,
q=q,
user_id=user_id,
page_size=page_size,
page_token=page_token,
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
    q: Union[Unset, str] = UNSET,
    user_id: Union[Unset, list[str]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListProjectMembersResponse200]]:
    """ 项目成员列表

     能看到该项目的人都可以查看；`q` 按邮箱或姓名搜索，`user_id`（可重复）只返回这些成员，按加入时间游标分页。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        user_id (Union[Unset, list[str]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListProjectMembersResponse200]
     """


    return (await asyncio_detailed(
        project=project,
client=client,
q=q,
user_id=user_id,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
