from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.break_glass_grant import BreakGlassGrant
from ...models.create_instance_share_request import CreateInstanceShareRequest
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: CreateInstanceShareRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}/shares".format(instance=instance,),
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
    body: CreateInstanceShareRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    """ 只读分享实例

     只读分享（M6 S1）。实例所有者把实例限时（15 分钟–7 天，默认 1 天）只读分享给同项目的有效成员，立即生效并通知被分享人。
    结果是 `kind` 为 `share` 的授权：`requester_id` 是被分享人，被分享人用 `POST /break-glass-grants/{id}:connect` 进入，
    所有者用 `:revoke` 随时收回；被分享人离开项目后 Gateway 立即拒绝。管理员不能代所有者分享。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是所有者）、`INVALID_ARGUMENT`（被分享人不是项目成员）、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateInstanceShareRequest):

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
    body: CreateInstanceShareRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    """ 只读分享实例

     只读分享（M6 S1）。实例所有者把实例限时（15 分钟–7 天，默认 1 天）只读分享给同项目的有效成员，立即生效并通知被分享人。
    结果是 `kind` 为 `share` 的授权：`requester_id` 是被分享人，被分享人用 `POST /break-glass-grants/{id}:connect` 进入，
    所有者用 `:revoke` 随时收回；被分享人离开项目后 Gateway 立即拒绝。管理员不能代所有者分享。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是所有者）、`INVALID_ARGUMENT`（被分享人不是项目成员）、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateInstanceShareRequest):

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
    body: CreateInstanceShareRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    """ 只读分享实例

     只读分享（M6 S1）。实例所有者把实例限时（15 分钟–7 天，默认 1 天）只读分享给同项目的有效成员，立即生效并通知被分享人。
    结果是 `kind` 为 `share` 的授权：`requester_id` 是被分享人，被分享人用 `POST /break-glass-grants/{id}:connect` 进入，
    所有者用 `:revoke` 随时收回；被分享人离开项目后 Gateway 立即拒绝。管理员不能代所有者分享。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是所有者）、`INVALID_ARGUMENT`（被分享人不是项目成员）、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateInstanceShareRequest):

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
    body: CreateInstanceShareRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    """ 只读分享实例

     只读分享（M6 S1）。实例所有者把实例限时（15 分钟–7 天，默认 1 天）只读分享给同项目的有效成员，立即生效并通知被分享人。
    结果是 `kind` 为 `share` 的授权：`requester_id` 是被分享人，被分享人用 `POST /break-glass-grants/{id}:connect` 进入，
    所有者用 `:revoke` 随时收回；被分享人离开项目后 Gateway 立即拒绝。管理员不能代所有者分享。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`（不是所有者）、`INVALID_ARGUMENT`（被分享人不是项目成员）、`CONFLICT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateInstanceShareRequest):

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
