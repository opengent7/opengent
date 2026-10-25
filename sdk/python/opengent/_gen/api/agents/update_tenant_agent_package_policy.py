from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_agent_package_policy import TenantAgentPackagePolicy
from ...models.update_tenant_agent_package_policy_request import (
    UpdateTenantAgentPackagePolicyRequest,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: UpdateTenantAgentPackagePolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/agent-package-policy",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantAgentPackagePolicy]]:
    if response.status_code == 200:
        response_200 = TenantAgentPackagePolicy.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantAgentPackagePolicy]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentPackagePolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 修改租户的 Agent 制品策略

     租户管理员，省略的字段不修改，写审计。变更在实例下次启动、唤醒或重启时生效。平台不允许租户覆盖时不能把 `cli_source` 改为
    `image` 或 `package`（`INVALID_STATE`，`details.reason=tenant_override_not_allowed`；改回 `inherit`
    总是允许）；部署没有
    配置对象存储时不能改为 `package`（`OBJECT_STORAGE_NOT_CONFIGURED`）。关闭 `member_version_choice` 后成员已有的选择被忽略
    （保留，不删除）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentPackagePolicyRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantAgentPackagePolicy]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentPackagePolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 修改租户的 Agent 制品策略

     租户管理员，省略的字段不修改，写审计。变更在实例下次启动、唤醒或重启时生效。平台不允许租户覆盖时不能把 `cli_source` 改为
    `image` 或 `package`（`INVALID_STATE`，`details.reason=tenant_override_not_allowed`；改回 `inherit`
    总是允许）；部署没有
    配置对象存储时不能改为 `package`（`OBJECT_STORAGE_NOT_CONFIGURED`）。关闭 `member_version_choice` 后成员已有的选择被忽略
    （保留，不删除）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentPackagePolicyRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantAgentPackagePolicy]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentPackagePolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 修改租户的 Agent 制品策略

     租户管理员，省略的字段不修改，写审计。变更在实例下次启动、唤醒或重启时生效。平台不允许租户覆盖时不能把 `cli_source` 改为
    `image` 或 `package`（`INVALID_STATE`，`details.reason=tenant_override_not_allowed`；改回 `inherit`
    总是允许）；部署没有
    配置对象存储时不能改为 `package`（`OBJECT_STORAGE_NOT_CONFIGURED`）。关闭 `member_version_choice` 后成员已有的选择被忽略
    （保留，不删除）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentPackagePolicyRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantAgentPackagePolicy]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentPackagePolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 修改租户的 Agent 制品策略

     租户管理员，省略的字段不修改，写审计。变更在实例下次启动、唤醒或重启时生效。平台不允许租户覆盖时不能把 `cli_source` 改为
    `image` 或 `package`（`INVALID_STATE`，`details.reason=tenant_override_not_allowed`；改回 `inherit`
    总是允许）；部署没有
    配置对象存储时不能改为 `package`（`OBJECT_STORAGE_NOT_CONFIGURED`）。关闭 `member_version_choice` 后成员已有的选择被忽略
    （保留，不删除）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`、`INVALID_STATE`、
    `OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentPackagePolicyRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantAgentPackagePolicy]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
