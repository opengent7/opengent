from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_session_revocation import InstanceSessionRevocation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:revoke-sessions".format(instance=instance,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceSessionRevocation]]:
    if response.status_code == 200:
        response_200 = InstanceSessionRevocation.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceSessionRevocation]]:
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceSessionRevocation]]:
    """ 吊销实例内的全部 T3 会话

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §7.3；平台模式下客户端隐藏 T3 自带的吊销入口，由本接口代替）。
    吊销实例内全部已兑换的 T3 会话（成员的各个设备与受控访问的会话），之后每个客户端都要重新经平台 `:connect` 取得配对凭据；
    平台层凭据不受影响。实例在运行中时立即经 Runtime Agent 吊销（`status=revoked`，`revoked_count` 为吊销数量）；
    其他状态记下待吊销标记，在实例下一次启动、配置 T3 之前吊销（`status=pending`）。运行中但 Runtime Agent 暂时不可达时返回
    `INSTANCE_UNAVAILABLE`，待吊销标记保留（下次停止或启动前仍会吊销），可以重试。写审计 `revokeInstanceSessions`
    （参数只有结果与数量）。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceSessionRevocation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceSessionRevocation]]:
    """ 吊销实例内的全部 T3 会话

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §7.3；平台模式下客户端隐藏 T3 自带的吊销入口，由本接口代替）。
    吊销实例内全部已兑换的 T3 会话（成员的各个设备与受控访问的会话），之后每个客户端都要重新经平台 `:connect` 取得配对凭据；
    平台层凭据不受影响。实例在运行中时立即经 Runtime Agent 吊销（`status=revoked`，`revoked_count` 为吊销数量）；
    其他状态记下待吊销标记，在实例下一次启动、配置 T3 之前吊销（`status=pending`）。运行中但 Runtime Agent 暂时不可达时返回
    `INSTANCE_UNAVAILABLE`，待吊销标记保留（下次停止或启动前仍会吊销），可以重试。写审计 `revokeInstanceSessions`
    （参数只有结果与数量）。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceSessionRevocation]
     """


    return sync_detailed(
        instance=instance,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceSessionRevocation]]:
    """ 吊销实例内的全部 T3 会话

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §7.3；平台模式下客户端隐藏 T3 自带的吊销入口，由本接口代替）。
    吊销实例内全部已兑换的 T3 会话（成员的各个设备与受控访问的会话），之后每个客户端都要重新经平台 `:connect` 取得配对凭据；
    平台层凭据不受影响。实例在运行中时立即经 Runtime Agent 吊销（`status=revoked`，`revoked_count` 为吊销数量）；
    其他状态记下待吊销标记，在实例下一次启动、配置 T3 之前吊销（`status=pending`）。运行中但 Runtime Agent 暂时不可达时返回
    `INSTANCE_UNAVAILABLE`，待吊销标记保留（下次停止或启动前仍会吊销），可以重试。写审计 `revokeInstanceSessions`
    （参数只有结果与数量）。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceSessionRevocation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceSessionRevocation]]:
    """ 吊销实例内的全部 T3 会话

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §7.3；平台模式下客户端隐藏 T3 自带的吊销入口，由本接口代替）。
    吊销实例内全部已兑换的 T3 会话（成员的各个设备与受控访问的会话），之后每个客户端都要重新经平台 `:connect` 取得配对凭据；
    平台层凭据不受影响。实例在运行中时立即经 Runtime Agent 吊销（`status=revoked`，`revoked_count` 为吊销数量）；
    其他状态记下待吊销标记，在实例下一次启动、配置 T3 之前吊销（`status=pending`）。运行中但 Runtime Agent 暂时不可达时返回
    `INSTANCE_UNAVAILABLE`，待吊销标记保留（下次停止或启动前仍会吊销），可以重试。写审计 `revokeInstanceSessions`
    （参数只有结果与数量）。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INSTANCE_UNAVAILABLE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceSessionRevocation]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
