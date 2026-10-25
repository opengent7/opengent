from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_agent_package_policy import TenantAgentPackagePolicy
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/agent-package-policy",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantAgentPackagePolicy]]:
    if response.status_code == 200:
        response_200 = TenantAgentPackagePolicy.from_dict(response.json())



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
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 租户的 Agent 制品策略

     租户管理员（需求文档 §9.5、§9.7，plan-execution-runtime.md 6.1，待确认第 243、249、250 项）。`cli_source`：`inherit`（默认）
    跟随平台的 Agent CLI 来源，`image` / `package` 只在平台允许租户覆盖（`tenant_override_allowed`）时生效。
    `member_version_choice`：成员可以为自己的实例选择已发布的版本（`setInstanceAgentVersions`，默认关）。`compatible_fallback`：
    解析出的版本与实例的 Runtime 不兼容时，`enabled` 选用通道中满足约束的最新发布版本，`disabled` 使用镜像中的 CLI 并告警，
    `inherit`（默认）跟随平台。只读字段给出平台设置与实际生效的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantAgentPackagePolicy]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 租户的 Agent 制品策略

     租户管理员（需求文档 §9.5、§9.7，plan-execution-runtime.md 6.1，待确认第 243、249、250 项）。`cli_source`：`inherit`（默认）
    跟随平台的 Agent CLI 来源，`image` / `package` 只在平台允许租户覆盖（`tenant_override_allowed`）时生效。
    `member_version_choice`：成员可以为自己的实例选择已发布的版本（`setInstanceAgentVersions`，默认关）。`compatible_fallback`：
    解析出的版本与实例的 Runtime 不兼容时，`enabled` 选用通道中满足约束的最新发布版本，`disabled` 使用镜像中的 CLI 并告警，
    `inherit`（默认）跟随平台。只读字段给出平台设置与实际生效的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantAgentPackagePolicy]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 租户的 Agent 制品策略

     租户管理员（需求文档 §9.5、§9.7，plan-execution-runtime.md 6.1，待确认第 243、249、250 项）。`cli_source`：`inherit`（默认）
    跟随平台的 Agent CLI 来源，`image` / `package` 只在平台允许租户覆盖（`tenant_override_allowed`）时生效。
    `member_version_choice`：成员可以为自己的实例选择已发布的版本（`setInstanceAgentVersions`，默认关）。`compatible_fallback`：
    解析出的版本与实例的 Runtime 不兼容时，`enabled` 选用通道中满足约束的最新发布版本，`disabled` 使用镜像中的 CLI 并告警，
    `inherit`（默认）跟随平台。只读字段给出平台设置与实际生效的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantAgentPackagePolicy]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantAgentPackagePolicy]]:
    """ 租户的 Agent 制品策略

     租户管理员（需求文档 §9.5、§9.7，plan-execution-runtime.md 6.1，待确认第 243、249、250 项）。`cli_source`：`inherit`（默认）
    跟随平台的 Agent CLI 来源，`image` / `package` 只在平台允许租户覆盖（`tenant_override_allowed`）时生效。
    `member_version_choice`：成员可以为自己的实例选择已发布的版本（`setInstanceAgentVersions`，默认关）。`compatible_fallback`：
    解析出的版本与实例的 Runtime 不兼容时，`enabled` 选用通道中满足约束的最新发布版本，`disabled` 使用镜像中的 CLI 并告警，
    `inherit`（默认）跟随平台。只读字段给出平台设置与实际生效的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantAgentPackagePolicy]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
