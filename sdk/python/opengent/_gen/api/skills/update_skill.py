from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.skill import Skill
from ...models.update_skill_request import UpdateSkillRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    skill: str,
    *,
    body: UpdateSkillRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/skills/{skill}".format(skill=skill,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Skill]]:
    if response.status_code == 200:
        response_200 = Skill.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Skill]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    skill: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSkillRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Skill]]:
    """ 修改Skill

     权限同新建。`status`：`active` / `disabled`（停用，不再下发）/ `blocked`（拉黑，只有租户管理员可以设置或解除；
    各实例在下次同步时移除并通知受影响的成员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        skill (str):  Example: skl_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSkillRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Skill]]
     """


    kwargs = _get_kwargs(
        skill=skill,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    skill: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSkillRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Skill]]:
    """ 修改Skill

     权限同新建。`status`：`active` / `disabled`（停用，不再下发）/ `blocked`（拉黑，只有租户管理员可以设置或解除；
    各实例在下次同步时移除并通知受影响的成员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        skill (str):  Example: skl_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSkillRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Skill]
     """


    return sync_detailed(
        skill=skill,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    skill: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSkillRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Skill]]:
    """ 修改Skill

     权限同新建。`status`：`active` / `disabled`（停用，不再下发）/ `blocked`（拉黑，只有租户管理员可以设置或解除；
    各实例在下次同步时移除并通知受影响的成员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        skill (str):  Example: skl_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSkillRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Skill]]
     """


    kwargs = _get_kwargs(
        skill=skill,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    skill: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateSkillRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Skill]]:
    """ 修改Skill

     权限同新建。`status`：`active` / `disabled`（停用，不再下发）/ `blocked`（拉黑，只有租户管理员可以设置或解除；
    各实例在下次同步时移除并通知受影响的成员）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        skill (str):  Example: skl_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateSkillRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Skill]
     """


    return (await asyncio_detailed(
        skill=skill,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
