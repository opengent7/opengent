from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.allow_capability_egress_request import AllowCapabilityEgressRequest
from ...models.capability_egress_list import CapabilityEgressList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    mcp_server: str,
    *,
    body: AllowCapabilityEgressRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/mcp-servers/{mcp_server}/egress:allow".format(mcp_server=mcp_server,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CapabilityEgressList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CapabilityEgressList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CapabilityEgressList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: AllowCapabilityEgressRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CapabilityEgressList, ErrorBody]]:
    """ 确认并放行MCP Server需要的域名

     管理员确认后才把域名加入出站白名单：租户公用条目由租户管理员确认，加入租户级放行规则；项目自用条目由租户管理员确认时
    直接加入项目级规则，由项目管理员确认时为每个域名提交放行申请（需求文档 §8.6.7 N4，租户管理员审批后生效）。
    规则来源记为 `capability`。`domains` 缺省时确认全部未放行的域名；只能确认该条目需要的域名，`denied` 的域名不处理。
    规则在 60 秒内下发到节点。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AllowCapabilityEgressRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CapabilityEgressList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        mcp_server=mcp_server,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: AllowCapabilityEgressRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CapabilityEgressList, ErrorBody]]:
    """ 确认并放行MCP Server需要的域名

     管理员确认后才把域名加入出站白名单：租户公用条目由租户管理员确认，加入租户级放行规则；项目自用条目由租户管理员确认时
    直接加入项目级规则，由项目管理员确认时为每个域名提交放行申请（需求文档 §8.6.7 N4，租户管理员审批后生效）。
    规则来源记为 `capability`。`domains` 缺省时确认全部未放行的域名；只能确认该条目需要的域名，`denied` 的域名不处理。
    规则在 60 秒内下发到节点。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AllowCapabilityEgressRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CapabilityEgressList, ErrorBody]
     """


    return sync_detailed(
        mcp_server=mcp_server,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: AllowCapabilityEgressRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CapabilityEgressList, ErrorBody]]:
    """ 确认并放行MCP Server需要的域名

     管理员确认后才把域名加入出站白名单：租户公用条目由租户管理员确认，加入租户级放行规则；项目自用条目由租户管理员确认时
    直接加入项目级规则，由项目管理员确认时为每个域名提交放行申请（需求文档 §8.6.7 N4，租户管理员审批后生效）。
    规则来源记为 `capability`。`domains` 缺省时确认全部未放行的域名；只能确认该条目需要的域名，`denied` 的域名不处理。
    规则在 60 秒内下发到节点。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AllowCapabilityEgressRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CapabilityEgressList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        mcp_server=mcp_server,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: AllowCapabilityEgressRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CapabilityEgressList, ErrorBody]]:
    """ 确认并放行MCP Server需要的域名

     管理员确认后才把域名加入出站白名单：租户公用条目由租户管理员确认，加入租户级放行规则；项目自用条目由租户管理员确认时
    直接加入项目级规则，由项目管理员确认时为每个域名提交放行申请（需求文档 §8.6.7 N4，租户管理员审批后生效）。
    规则来源记为 `capability`。`domains` 缺省时确认全部未放行的域名；只能确认该条目需要的域名，`denied` 的域名不处理。
    规则在 60 秒内下发到节点。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (AllowCapabilityEgressRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CapabilityEgressList, ErrorBody]
     """


    return (await asyncio_detailed(
        mcp_server=mcp_server,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
