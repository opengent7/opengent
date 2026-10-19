from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance import Instance
from ...models.transfer_instance_request import TransferInstanceRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: TransferInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:transfer".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Instance]]:
    if response.status_code == 200:
        response_200 = Instance.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Instance]]:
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
    body: TransferInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Instance]]:
    """ 转移实例所有权

     租户管理员把实例转给同一项目中的其他成员（需求文档 §5.3.5，成员被移出项目或离职后）。只允许不占用计算资源的实例
    （`stopped`、`hibernated`、`failed`、`archived`）：原所有者立即失去访问，实例中的 T3 会话在下次启动前清除，原所有者的
    个人密钥绑定被解除，实例的快照随实例转给新所有者（计入新所有者的存储配额）。新所有者在该项目中已有同名实例时返回
    `CONFLICT`。
    错误码：`NOT_FOUND`（含新所有者不是该项目的成员）、`PERMISSION_DENIED`（非租户管理员）、`INVALID_STATE`、`CONFLICT`、
    `INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TransferInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Instance]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: TransferInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Instance]]:
    """ 转移实例所有权

     租户管理员把实例转给同一项目中的其他成员（需求文档 §5.3.5，成员被移出项目或离职后）。只允许不占用计算资源的实例
    （`stopped`、`hibernated`、`failed`、`archived`）：原所有者立即失去访问，实例中的 T3 会话在下次启动前清除，原所有者的
    个人密钥绑定被解除，实例的快照随实例转给新所有者（计入新所有者的存储配额）。新所有者在该项目中已有同名实例时返回
    `CONFLICT`。
    错误码：`NOT_FOUND`（含新所有者不是该项目的成员）、`PERMISSION_DENIED`（非租户管理员）、`INVALID_STATE`、`CONFLICT`、
    `INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TransferInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Instance]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: TransferInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Instance]]:
    """ 转移实例所有权

     租户管理员把实例转给同一项目中的其他成员（需求文档 §5.3.5，成员被移出项目或离职后）。只允许不占用计算资源的实例
    （`stopped`、`hibernated`、`failed`、`archived`）：原所有者立即失去访问，实例中的 T3 会话在下次启动前清除，原所有者的
    个人密钥绑定被解除，实例的快照随实例转给新所有者（计入新所有者的存储配额）。新所有者在该项目中已有同名实例时返回
    `CONFLICT`。
    错误码：`NOT_FOUND`（含新所有者不是该项目的成员）、`PERMISSION_DENIED`（非租户管理员）、`INVALID_STATE`、`CONFLICT`、
    `INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TransferInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Instance]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: TransferInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Instance]]:
    """ 转移实例所有权

     租户管理员把实例转给同一项目中的其他成员（需求文档 §5.3.5，成员被移出项目或离职后）。只允许不占用计算资源的实例
    （`stopped`、`hibernated`、`failed`、`archived`）：原所有者立即失去访问，实例中的 T3 会话在下次启动前清除，原所有者的
    个人密钥绑定被解除，实例的快照随实例转给新所有者（计入新所有者的存储配额）。新所有者在该项目中已有同名实例时返回
    `CONFLICT`。
    错误码：`NOT_FOUND`（含新所有者不是该项目的成员）、`PERMISSION_DENIED`（非租户管理员）、`INVALID_STATE`、`CONFLICT`、
    `INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TransferInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Instance]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
