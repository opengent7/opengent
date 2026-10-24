from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_model_virtual_key_request import CreateModelVirtualKeyRequest
from ...models.created_model_virtual_key import CreatedModelVirtualKey
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: CreateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/me/model-keys",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CreatedModelVirtualKey, ErrorBody]]:
    if response.status_code == 201:
        response_201 = CreatedModelVirtualKey.from_dict(response.json())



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

    if response.status_code == 422:
        response_422 = ErrorBody.from_dict(response.json())



        return response_422

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CreatedModelVirtualKey, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Response[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 签发模型 API Key（虚拟 Key）

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为调用者本人签发一个模型网关虚拟 Key（P1），供实例之外的调用方（桌面端本地模式、脚本、CI）经推理入口调用本租户已发布的
    路由组：`Authorization: Bearer ogvk.<id>.<secret>` 或 `x-api-key`。令牌只在本响应中出现一次，数据库只保存哈希。
    - 租户安全策略 `allow_model_virtual_keys` 必须开启（默认关闭），否则
    `PERMISSION_DENIED`（`details.reason=model_virtual_keys_disabled`）。
    - `project_id` 必填：调用者必须是该项目的成员且项目未归档（否则 `NOT_FOUND`）；请求按该项目可用的路由组解析，用量记在本人与该项目。
    - 有效期必填语义：`ttl_days` 省略时为 30 天与策略上限中的较小者，不能超过策略 `model_virtual_key_max_ttl_days`（默认 90）。
    - 可选 `instance_id` 把 Key 绑定到本人在该项目中的一个实例：实例删除后 Key 立即失效。
    - 可选 `route_group_ids`（本租户的路由组）与 `model_patterns`（`path.Match` 语法，例如 `claude-*`）限制可用模型；空为不限制。
    - 服务账号以自己的 API Key（`write` 范围）调用即为项目机器人 Key（D-066）；个人 API Token 默认不能签发（`PERMISSION_DENIED`，
      `details.reason=personal_token`），超级管理员开启平台设置 `personal_tokens_manage_model_keys` 后可以（D-084 第 150
    项）。
    - 签发人范围（租户策略 `model_virtual_key_issuers`，项目 `model_key_issuers` 可覆盖，D-084 第 151 项）为 `project_admins`
    时
      只有该项目的项目管理员与租户管理员可以签发（服务账号不受限制），否则 `PERMISSION_DENIED`（`details.reason=project_admins_only`）。
    - 部署未开放推理入口（`model_gateway.enabled` 与 `model_gateway.public_url`）时 `UNAVAILABLE`。
    - 每个成员在租户内的有效 Key 数不超过租户策略 `model_virtual_key_member_limit`（默认 20，`QUOTA_EXCEEDED`，`details.limit`）。
    写审计 `createMyModelKey`（不含令牌）与 Key 事件 `issue`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`QUOTA_EXCEEDED`、`UNAVAILABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedModelVirtualKey, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 签发模型 API Key（虚拟 Key）

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为调用者本人签发一个模型网关虚拟 Key（P1），供实例之外的调用方（桌面端本地模式、脚本、CI）经推理入口调用本租户已发布的
    路由组：`Authorization: Bearer ogvk.<id>.<secret>` 或 `x-api-key`。令牌只在本响应中出现一次，数据库只保存哈希。
    - 租户安全策略 `allow_model_virtual_keys` 必须开启（默认关闭），否则
    `PERMISSION_DENIED`（`details.reason=model_virtual_keys_disabled`）。
    - `project_id` 必填：调用者必须是该项目的成员且项目未归档（否则 `NOT_FOUND`）；请求按该项目可用的路由组解析，用量记在本人与该项目。
    - 有效期必填语义：`ttl_days` 省略时为 30 天与策略上限中的较小者，不能超过策略 `model_virtual_key_max_ttl_days`（默认 90）。
    - 可选 `instance_id` 把 Key 绑定到本人在该项目中的一个实例：实例删除后 Key 立即失效。
    - 可选 `route_group_ids`（本租户的路由组）与 `model_patterns`（`path.Match` 语法，例如 `claude-*`）限制可用模型；空为不限制。
    - 服务账号以自己的 API Key（`write` 范围）调用即为项目机器人 Key（D-066）；个人 API Token 默认不能签发（`PERMISSION_DENIED`，
      `details.reason=personal_token`），超级管理员开启平台设置 `personal_tokens_manage_model_keys` 后可以（D-084 第 150
    项）。
    - 签发人范围（租户策略 `model_virtual_key_issuers`，项目 `model_key_issuers` 可覆盖，D-084 第 151 项）为 `project_admins`
    时
      只有该项目的项目管理员与租户管理员可以签发（服务账号不受限制），否则 `PERMISSION_DENIED`（`details.reason=project_admins_only`）。
    - 部署未开放推理入口（`model_gateway.enabled` 与 `model_gateway.public_url`）时 `UNAVAILABLE`。
    - 每个成员在租户内的有效 Key 数不超过租户策略 `model_virtual_key_member_limit`（默认 20，`QUOTA_EXCEEDED`，`details.limit`）。
    写审计 `createMyModelKey`（不含令牌）与 Key 事件 `issue`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`QUOTA_EXCEEDED`、`UNAVAILABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedModelVirtualKey, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Response[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 签发模型 API Key（虚拟 Key）

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为调用者本人签发一个模型网关虚拟 Key（P1），供实例之外的调用方（桌面端本地模式、脚本、CI）经推理入口调用本租户已发布的
    路由组：`Authorization: Bearer ogvk.<id>.<secret>` 或 `x-api-key`。令牌只在本响应中出现一次，数据库只保存哈希。
    - 租户安全策略 `allow_model_virtual_keys` 必须开启（默认关闭），否则
    `PERMISSION_DENIED`（`details.reason=model_virtual_keys_disabled`）。
    - `project_id` 必填：调用者必须是该项目的成员且项目未归档（否则 `NOT_FOUND`）；请求按该项目可用的路由组解析，用量记在本人与该项目。
    - 有效期必填语义：`ttl_days` 省略时为 30 天与策略上限中的较小者，不能超过策略 `model_virtual_key_max_ttl_days`（默认 90）。
    - 可选 `instance_id` 把 Key 绑定到本人在该项目中的一个实例：实例删除后 Key 立即失效。
    - 可选 `route_group_ids`（本租户的路由组）与 `model_patterns`（`path.Match` 语法，例如 `claude-*`）限制可用模型；空为不限制。
    - 服务账号以自己的 API Key（`write` 范围）调用即为项目机器人 Key（D-066）；个人 API Token 默认不能签发（`PERMISSION_DENIED`，
      `details.reason=personal_token`），超级管理员开启平台设置 `personal_tokens_manage_model_keys` 后可以（D-084 第 150
    项）。
    - 签发人范围（租户策略 `model_virtual_key_issuers`，项目 `model_key_issuers` 可覆盖，D-084 第 151 项）为 `project_admins`
    时
      只有该项目的项目管理员与租户管理员可以签发（服务账号不受限制），否则 `PERMISSION_DENIED`（`details.reason=project_admins_only`）。
    - 部署未开放推理入口（`model_gateway.enabled` 与 `model_gateway.public_url`）时 `UNAVAILABLE`。
    - 每个成员在租户内的有效 Key 数不超过租户策略 `model_virtual_key_member_limit`（默认 20，`QUOTA_EXCEEDED`，`details.limit`）。
    写审计 `createMyModelKey`（不含令牌）与 Key 事件 `issue`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`QUOTA_EXCEEDED`、`UNAVAILABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedModelVirtualKey, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelVirtualKeyRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[CreatedModelVirtualKey, ErrorBody]]:
    """ 签发模型 API Key（虚拟 Key）

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    为调用者本人签发一个模型网关虚拟 Key（P1），供实例之外的调用方（桌面端本地模式、脚本、CI）经推理入口调用本租户已发布的
    路由组：`Authorization: Bearer ogvk.<id>.<secret>` 或 `x-api-key`。令牌只在本响应中出现一次，数据库只保存哈希。
    - 租户安全策略 `allow_model_virtual_keys` 必须开启（默认关闭），否则
    `PERMISSION_DENIED`（`details.reason=model_virtual_keys_disabled`）。
    - `project_id` 必填：调用者必须是该项目的成员且项目未归档（否则 `NOT_FOUND`）；请求按该项目可用的路由组解析，用量记在本人与该项目。
    - 有效期必填语义：`ttl_days` 省略时为 30 天与策略上限中的较小者，不能超过策略 `model_virtual_key_max_ttl_days`（默认 90）。
    - 可选 `instance_id` 把 Key 绑定到本人在该项目中的一个实例：实例删除后 Key 立即失效。
    - 可选 `route_group_ids`（本租户的路由组）与 `model_patterns`（`path.Match` 语法，例如 `claude-*`）限制可用模型；空为不限制。
    - 服务账号以自己的 API Key（`write` 范围）调用即为项目机器人 Key（D-066）；个人 API Token 默认不能签发（`PERMISSION_DENIED`，
      `details.reason=personal_token`），超级管理员开启平台设置 `personal_tokens_manage_model_keys` 后可以（D-084 第 150
    项）。
    - 签发人范围（租户策略 `model_virtual_key_issuers`，项目 `model_key_issuers` 可覆盖，D-084 第 151 项）为 `project_admins`
    时
      只有该项目的项目管理员与租户管理员可以签发（服务账号不受限制），否则 `PERMISSION_DENIED`（`details.reason=project_admins_only`）。
    - 部署未开放推理入口（`model_gateway.enabled` 与 `model_gateway.public_url`）时 `UNAVAILABLE`。
    - 每个成员在租户内的有效 Key 数不超过租户策略 `model_virtual_key_member_limit`（默认 20，`QUOTA_EXCEEDED`，`details.limit`）。
    写审计 `createMyModelKey`（不含令牌）与 Key 事件 `issue`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`QUOTA_EXCEEDED`、`UNAVAILABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelVirtualKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedModelVirtualKey, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
