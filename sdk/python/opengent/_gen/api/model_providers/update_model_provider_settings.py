from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_provider_settings import ModelProviderSettings
from ...models.model_provider_settings_update import ModelProviderSettingsUpdate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: ModelProviderSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/model-provider-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelProviderSettings]]:
    if response.status_code == 200:
        response_200 = ModelProviderSettings.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelProviderSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: ModelProviderSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProviderSettings]]:
    """ 修改模型供应商设置

     租户管理员，写审计 `updateModelProviderSettings`。开启 `auto_test` 后：手动测试的结果（是否成功、失败分类、耗时与时间，不含上游
    正文、地址与 Key）保存在供应商上，列表与详情返回 `last_test`；控制面按部署配置 `model_providers.auto_test_interval`（默认 6 小时，
    响应的 `auto_test_interval_minutes`）经 Gateway 自动测试每个供应商并更新结果（自动测试不写审计，只写日志）。修改供应商时清除
    它的结果；关闭开关时清除本租户全部结果并停止自动测试。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ModelProviderSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProviderSettings]]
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
    body: ModelProviderSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelProviderSettings]]:
    """ 修改模型供应商设置

     租户管理员，写审计 `updateModelProviderSettings`。开启 `auto_test` 后：手动测试的结果（是否成功、失败分类、耗时与时间，不含上游
    正文、地址与 Key）保存在供应商上，列表与详情返回 `last_test`；控制面按部署配置 `model_providers.auto_test_interval`（默认 6 小时，
    响应的 `auto_test_interval_minutes`）经 Gateway 自动测试每个供应商并更新结果（自动测试不写审计，只写日志）。修改供应商时清除
    它的结果；关闭开关时清除本租户全部结果并停止自动测试。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ModelProviderSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProviderSettings]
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
    body: ModelProviderSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProviderSettings]]:
    """ 修改模型供应商设置

     租户管理员，写审计 `updateModelProviderSettings`。开启 `auto_test` 后：手动测试的结果（是否成功、失败分类、耗时与时间，不含上游
    正文、地址与 Key）保存在供应商上，列表与详情返回 `last_test`；控制面按部署配置 `model_providers.auto_test_interval`（默认 6 小时，
    响应的 `auto_test_interval_minutes`）经 Gateway 自动测试每个供应商并更新结果（自动测试不写审计，只写日志）。修改供应商时清除
    它的结果；关闭开关时清除本租户全部结果并停止自动测试。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ModelProviderSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProviderSettings]]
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
    body: ModelProviderSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelProviderSettings]]:
    """ 修改模型供应商设置

     租户管理员，写审计 `updateModelProviderSettings`。开启 `auto_test` 后：手动测试的结果（是否成功、失败分类、耗时与时间，不含上游
    正文、地址与 Key）保存在供应商上，列表与详情返回 `last_test`；控制面按部署配置 `model_providers.auto_test_interval`（默认 6 小时，
    响应的 `auto_test_interval_minutes`）经 Gateway 自动测试每个供应商并更新结果（自动测试不写审计，只写日志）。修改供应商时清除
    它的结果；关闭开关时清除本租户全部结果并停止自动测试。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ModelProviderSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProviderSettings]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
