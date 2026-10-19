from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.break_glass_grant import BreakGlassGrant
from ...models.create_break_glass_grant_request import CreateBreakGlassGrantRequest
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: CreateBreakGlassGrantRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}/break-glass-grants".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    if response.status_code == 201:
        response_201 = BreakGlassGrant.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateBreakGlassGrantRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    """ 申请受控访问

     受控访问（Break-glass，需求文档 §3.2、§7.3，P1）。租户管理员或实例所在项目的项目管理员填写原因（10–500 字）与时长
    （15–240 分钟，默认 60）后申请只读进入他人实例；实例所有者本人不需要申请（`INVALID_ARGUMENT`）。
    租户审批方式为 `notify` 时立即生效并通知所有者；为 `owner_approval` 时等待所有者在 30 分钟内批准，超时自动拒绝。
    同一申请人对同一实例同时只能有一个待审批或生效中的授权（`CONFLICT`）。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateBreakGlassGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[BreakGlassGrant, ErrorBody]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateBreakGlassGrantRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    """ 申请受控访问

     受控访问（Break-glass，需求文档 §3.2、§7.3，P1）。租户管理员或实例所在项目的项目管理员填写原因（10–500 字）与时长
    （15–240 分钟，默认 60）后申请只读进入他人实例；实例所有者本人不需要申请（`INVALID_ARGUMENT`）。
    租户审批方式为 `notify` 时立即生效并通知所有者；为 `owner_approval` 时等待所有者在 30 分钟内批准，超时自动拒绝。
    同一申请人对同一实例同时只能有一个待审批或生效中的授权（`CONFLICT`）。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateBreakGlassGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[BreakGlassGrant, ErrorBody]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateBreakGlassGrantRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    """ 申请受控访问

     受控访问（Break-glass，需求文档 §3.2、§7.3，P1）。租户管理员或实例所在项目的项目管理员填写原因（10–500 字）与时长
    （15–240 分钟，默认 60）后申请只读进入他人实例；实例所有者本人不需要申请（`INVALID_ARGUMENT`）。
    租户审批方式为 `notify` 时立即生效并通知所有者；为 `owner_approval` 时等待所有者在 30 分钟内批准，超时自动拒绝。
    同一申请人对同一实例同时只能有一个待审批或生效中的授权（`CONFLICT`）。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateBreakGlassGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[BreakGlassGrant, ErrorBody]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateBreakGlassGrantRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    """ 申请受控访问

     受控访问（Break-glass，需求文档 §3.2、§7.3，P1）。租户管理员或实例所在项目的项目管理员填写原因（10–500 字）与时长
    （15–240 分钟，默认 60）后申请只读进入他人实例；实例所有者本人不需要申请（`INVALID_ARGUMENT`）。
    租户审批方式为 `notify` 时立即生效并通知所有者；为 `owner_approval` 时等待所有者在 30 分钟内批准，超时自动拒绝。
    同一申请人对同一实例同时只能有一个待审批或生效中的授权（`CONFLICT`）。必须以登录会话调用。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateBreakGlassGrantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[BreakGlassGrant, ErrorBody]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
