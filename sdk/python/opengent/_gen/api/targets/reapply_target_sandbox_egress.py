from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_reapply import EgressReapply
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    target: str,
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
        "url": "/targets/{target}:reapply-egress".format(target=target,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressReapply, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressReapply.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressReapply, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressReapply, ErrorBody]]:
    """ 对已有沙箱重新下发出站规则

     租户管理员（D-084，确认事项 106）。tunnel 方式的出站规则在沙箱创建时确定、恢复时不重新下发：M7-1 修复之前创建的 E2B
    沙箱仍按域名放行平台地址，`8.8.8.8` 因此对实例放开。这个操作把目标上运行中沙箱的规则整体替换为当前规则（默认拒绝，只按
    IP 放行平台地址；E2B 先把平台主机名固定到沙箱的 `/etc/hosts`），同步执行并逐个实例返回结果，写审计
    `reapplyTargetSandboxEgress`（各结果的数量与已下发的实例）。目前只有 E2B 云（`hosting=saas`，`PUT /sandboxes/{id}/network`）
    支持；E2B Embed、CubeSandbox 与其他驱动返回 `unsupported`，需要重建实例。可以重复执行。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`（不是沙箱目标；出站方式为 `platform` 时
    `details.reason=egress_mode_platform`，
    这类目标的规则由出站同步任务调和）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressReapply, ErrorBody]]
     """


    kwargs = _get_kwargs(
        target=target,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressReapply, ErrorBody]]:
    """ 对已有沙箱重新下发出站规则

     租户管理员（D-084，确认事项 106）。tunnel 方式的出站规则在沙箱创建时确定、恢复时不重新下发：M7-1 修复之前创建的 E2B
    沙箱仍按域名放行平台地址，`8.8.8.8` 因此对实例放开。这个操作把目标上运行中沙箱的规则整体替换为当前规则（默认拒绝，只按
    IP 放行平台地址；E2B 先把平台主机名固定到沙箱的 `/etc/hosts`），同步执行并逐个实例返回结果，写审计
    `reapplyTargetSandboxEgress`（各结果的数量与已下发的实例）。目前只有 E2B 云（`hosting=saas`，`PUT /sandboxes/{id}/network`）
    支持；E2B Embed、CubeSandbox 与其他驱动返回 `unsupported`，需要重建实例。可以重复执行。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`（不是沙箱目标；出站方式为 `platform` 时
    `details.reason=egress_mode_platform`，
    这类目标的规则由出站同步任务调和）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressReapply, ErrorBody]
     """


    return sync_detailed(
        target=target,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressReapply, ErrorBody]]:
    """ 对已有沙箱重新下发出站规则

     租户管理员（D-084，确认事项 106）。tunnel 方式的出站规则在沙箱创建时确定、恢复时不重新下发：M7-1 修复之前创建的 E2B
    沙箱仍按域名放行平台地址，`8.8.8.8` 因此对实例放开。这个操作把目标上运行中沙箱的规则整体替换为当前规则（默认拒绝，只按
    IP 放行平台地址；E2B 先把平台主机名固定到沙箱的 `/etc/hosts`），同步执行并逐个实例返回结果，写审计
    `reapplyTargetSandboxEgress`（各结果的数量与已下发的实例）。目前只有 E2B 云（`hosting=saas`，`PUT /sandboxes/{id}/network`）
    支持；E2B Embed、CubeSandbox 与其他驱动返回 `unsupported`，需要重建实例。可以重复执行。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`（不是沙箱目标；出站方式为 `platform` 时
    `details.reason=egress_mode_platform`，
    这类目标的规则由出站同步任务调和）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressReapply, ErrorBody]]
     """


    kwargs = _get_kwargs(
        target=target,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressReapply, ErrorBody]]:
    """ 对已有沙箱重新下发出站规则

     租户管理员（D-084，确认事项 106）。tunnel 方式的出站规则在沙箱创建时确定、恢复时不重新下发：M7-1 修复之前创建的 E2B
    沙箱仍按域名放行平台地址，`8.8.8.8` 因此对实例放开。这个操作把目标上运行中沙箱的规则整体替换为当前规则（默认拒绝，只按
    IP 放行平台地址；E2B 先把平台主机名固定到沙箱的 `/etc/hosts`），同步执行并逐个实例返回结果，写审计
    `reapplyTargetSandboxEgress`（各结果的数量与已下发的实例）。目前只有 E2B 云（`hosting=saas`，`PUT /sandboxes/{id}/network`）
    支持；E2B Embed、CubeSandbox 与其他驱动返回 `unsupported`，需要重建实例。可以重复执行。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`（不是沙箱目标；出站方式为 `platform` 时
    `details.reason=egress_mode_platform`，
    这类目标的规则由出站同步任务调和）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressReapply, ErrorBody]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
