from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.effective_lifecycle_policy import EffectiveLifecyclePolicy
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    instance_id: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    instance_class: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["instance_id"] = instance_id

    params["project_id"] = project_id

    params["target_id"] = target_id

    params["instance_class"] = instance_class


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/lifecycle-policies:effective",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EffectiveLifecyclePolicy, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EffectiveLifecyclePolicy.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EffectiveLifecyclePolicy, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    instance_class: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EffectiveLifecyclePolicy, ErrorBody]]:
    r""" 生效策略预览

     按层级合并后的最终值与每个值的来源（需求文档 §10.2.7\"生效策略预览\"）。指定 `instance_id` 时为该实例（所有者或管理员）；
    否则按 `project_id`（必填）与可选的 `target_id`、`instance_class` 计算（项目成员可查看；`target_id` 必须对该项目可见，
    否则 `NOT_FOUND`）。`member_idle_timeout` 给出成员可设置的存活时间范围。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        project_id (Union[Unset, str]):
        target_id (Union[Unset, str]):
        instance_class (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EffectiveLifecyclePolicy, ErrorBody]]
     """


    kwargs = _get_kwargs(
        instance_id=instance_id,
project_id=project_id,
target_id=target_id,
instance_class=instance_class,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    instance_class: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EffectiveLifecyclePolicy, ErrorBody]]:
    r""" 生效策略预览

     按层级合并后的最终值与每个值的来源（需求文档 §10.2.7\"生效策略预览\"）。指定 `instance_id` 时为该实例（所有者或管理员）；
    否则按 `project_id`（必填）与可选的 `target_id`、`instance_class` 计算（项目成员可查看；`target_id` 必须对该项目可见，
    否则 `NOT_FOUND`）。`member_idle_timeout` 给出成员可设置的存活时间范围。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        project_id (Union[Unset, str]):
        target_id (Union[Unset, str]):
        instance_class (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EffectiveLifecyclePolicy, ErrorBody]
     """


    return sync_detailed(
        client=client,
instance_id=instance_id,
project_id=project_id,
target_id=target_id,
instance_class=instance_class,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    instance_class: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EffectiveLifecyclePolicy, ErrorBody]]:
    r""" 生效策略预览

     按层级合并后的最终值与每个值的来源（需求文档 §10.2.7\"生效策略预览\"）。指定 `instance_id` 时为该实例（所有者或管理员）；
    否则按 `project_id`（必填）与可选的 `target_id`、`instance_class` 计算（项目成员可查看；`target_id` 必须对该项目可见，
    否则 `NOT_FOUND`）。`member_idle_timeout` 给出成员可设置的存活时间范围。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        project_id (Union[Unset, str]):
        target_id (Union[Unset, str]):
        instance_class (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EffectiveLifecyclePolicy, ErrorBody]]
     """


    kwargs = _get_kwargs(
        instance_id=instance_id,
project_id=project_id,
target_id=target_id,
instance_class=instance_class,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    instance_id: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    instance_class: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EffectiveLifecyclePolicy, ErrorBody]]:
    r""" 生效策略预览

     按层级合并后的最终值与每个值的来源（需求文档 §10.2.7\"生效策略预览\"）。指定 `instance_id` 时为该实例（所有者或管理员）；
    否则按 `project_id`（必填）与可选的 `target_id`、`instance_class` 计算（项目成员可查看；`target_id` 必须对该项目可见，
    否则 `NOT_FOUND`）。`member_idle_timeout` 给出成员可设置的存活时间范围。错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        instance_id (Union[Unset, str]):
        project_id (Union[Unset, str]):
        target_id (Union[Unset, str]):
        instance_class (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EffectiveLifecyclePolicy, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
instance_id=instance_id,
project_id=project_id,
target_id=target_id,
instance_class=instance_class,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
