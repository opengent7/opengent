from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.add_project_member_request import AddProjectMemberRequest
from ...models.error_body import ErrorBody
from ...models.project_member import ProjectMember
from ...types import UNSET, Response, Unset


def _get_kwargs(
    project: str,
    *,
    body: AddProjectMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/projects/{project}/members".format(project=project,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ProjectMember]]:
    if response.status_code == 201:
        response_201 = ProjectMember.from_dict(response.json())



        return response_201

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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ProjectMember]]:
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
    body: AddProjectMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ProjectMember]]:
    """ 添加项目成员

     项目管理员、租户管理员或超级管理员。被添加的用户必须是本租户的有效成员，否则返回 `NOT_FOUND`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`CONFLICT`（已是项目成员）、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AddProjectMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ProjectMember]]
     """


    kwargs = _get_kwargs(
        project=project,
body=body,
idempotency_key=idempotency_key,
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
    body: AddProjectMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ProjectMember]]:
    """ 添加项目成员

     项目管理员、租户管理员或超级管理员。被添加的用户必须是本租户的有效成员，否则返回 `NOT_FOUND`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`CONFLICT`（已是项目成员）、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AddProjectMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ProjectMember]
     """


    return sync_detailed(
        project=project,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    project: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: AddProjectMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ProjectMember]]:
    """ 添加项目成员

     项目管理员、租户管理员或超级管理员。被添加的用户必须是本租户的有效成员，否则返回 `NOT_FOUND`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`CONFLICT`（已是项目成员）、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AddProjectMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ProjectMember]]
     """


    kwargs = _get_kwargs(
        project=project,
body=body,
idempotency_key=idempotency_key,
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
    body: AddProjectMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ProjectMember]]:
    """ 添加项目成员

     项目管理员、租户管理员或超级管理员。被添加的用户必须是本租户的有效成员，否则返回 `NOT_FOUND`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`CONFLICT`（已是项目成员）、`INVALID_ARGUMENT`。

    Args:
        project (str):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AddProjectMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ProjectMember]
     """


    return (await asyncio_detailed(
        project=project,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
