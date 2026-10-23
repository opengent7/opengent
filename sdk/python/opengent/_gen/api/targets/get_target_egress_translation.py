from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_translation import EgressTranslation
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    target: str,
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
        "url": "/targets/{target}/egress-translation".format(target=target,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressTranslation, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressTranslation.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressTranslation, ErrorBody]]:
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
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressTranslation, ErrorBody]]:
    r""" 沙箱目标的原生出站策略预览

     租户管理员（M7-6，`egress=platform`）。把租户级出站规则与启用的预设（给出 `project_id` 时加上该项目的规则）翻译为目标驱动的原生
    出站策略，返回翻译结果与损失。目标为 `tunnel` 时同样可以预览，供选择出站方式前确认。翻译按\"失败即收紧\"：平台不能精确表达的
    规则只翻译得更窄或丢弃（`losses[].dropped=true`），不会更宽；云元数据地址与主机名、私有地址段任何情况下不放行。
    驱动不支持原生策略时 `supported=false`。`error` 非空表示整个策略不能下发（`egress_policy_too_large`：超过平台条数上限；
    `egress_red_line_unenforceable`：平台不能保证红线），此时不能选择 `platform`，已是 `platform` 的目标上该项目的实例只放行平台地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标或项目不存在）、`INVALID_STATE`（不是沙箱目标）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressTranslation, ErrorBody]]
     """


    kwargs = _get_kwargs(
        target=target,
project_id=project_id,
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
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressTranslation, ErrorBody]]:
    r""" 沙箱目标的原生出站策略预览

     租户管理员（M7-6，`egress=platform`）。把租户级出站规则与启用的预设（给出 `project_id` 时加上该项目的规则）翻译为目标驱动的原生
    出站策略，返回翻译结果与损失。目标为 `tunnel` 时同样可以预览，供选择出站方式前确认。翻译按\"失败即收紧\"：平台不能精确表达的
    规则只翻译得更窄或丢弃（`losses[].dropped=true`），不会更宽；云元数据地址与主机名、私有地址段任何情况下不放行。
    驱动不支持原生策略时 `supported=false`。`error` 非空表示整个策略不能下发（`egress_policy_too_large`：超过平台条数上限；
    `egress_red_line_unenforceable`：平台不能保证红线），此时不能选择 `platform`，已是 `platform` 的目标上该项目的实例只放行平台地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标或项目不存在）、`INVALID_STATE`（不是沙箱目标）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressTranslation, ErrorBody]
     """


    return sync_detailed(
        target=target,
client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressTranslation, ErrorBody]]:
    r""" 沙箱目标的原生出站策略预览

     租户管理员（M7-6，`egress=platform`）。把租户级出站规则与启用的预设（给出 `project_id` 时加上该项目的规则）翻译为目标驱动的原生
    出站策略，返回翻译结果与损失。目标为 `tunnel` 时同样可以预览，供选择出站方式前确认。翻译按\"失败即收紧\"：平台不能精确表达的
    规则只翻译得更窄或丢弃（`losses[].dropped=true`），不会更宽；云元数据地址与主机名、私有地址段任何情况下不放行。
    驱动不支持原生策略时 `supported=false`。`error` 非空表示整个策略不能下发（`egress_policy_too_large`：超过平台条数上限；
    `egress_red_line_unenforceable`：平台不能保证红线），此时不能选择 `platform`，已是 `platform` 的目标上该项目的实例只放行平台地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标或项目不存在）、`INVALID_STATE`（不是沙箱目标）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressTranslation, ErrorBody]]
     """


    kwargs = _get_kwargs(
        target=target,
project_id=project_id,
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
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressTranslation, ErrorBody]]:
    r""" 沙箱目标的原生出站策略预览

     租户管理员（M7-6，`egress=platform`）。把租户级出站规则与启用的预设（给出 `project_id` 时加上该项目的规则）翻译为目标驱动的原生
    出站策略，返回翻译结果与损失。目标为 `tunnel` 时同样可以预览，供选择出站方式前确认。翻译按\"失败即收紧\"：平台不能精确表达的
    规则只翻译得更窄或丢弃（`losses[].dropped=true`），不会更宽；云元数据地址与主机名、私有地址段任何情况下不放行。
    驱动不支持原生策略时 `supported=false`。`error` 非空表示整个策略不能下发（`egress_policy_too_large`：超过平台条数上限；
    `egress_red_line_unenforceable`：平台不能保证红线），此时不能选择 `platform`，已是 `platform` 的目标上该项目的实例只放行平台地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标或项目不存在）、`INVALID_STATE`（不是沙箱目标）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressTranslation, ErrorBody]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
