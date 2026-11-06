from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_key_model_list import ModelKeyModelList
from ...types import UNSET, Response


def _get_kwargs(
    *,
    project_id: str,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/me/model-keys/models",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelKeyModelList]]:
    if response.status_code == 200:
        response_200 = ModelKeyModelList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelKeyModelList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: str,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelKeyModelList]]:
    """ 模型 API Key 可用的模型

     调用者在指定项目中经模型 API Key（虚拟 Key）能使用的模型：项目可用的已发布路由组的对外模型名，按客户端协议列出
    （`anthropic` 为 Anthropic Messages，`responses` 为 OpenAI Responses，`chat` 为 Chat
    Completions；能经协议转换使用的也列出，
    与实例经模型网关得到的列表相同规则）。只读元数据，不含连接、账户与凭据。桌面端本地模式据此为 Claude Code / Codex 写入
    模型列表（D-098）。`project_id` 必填，调用者必须是该项目的成员（否则 `NOT_FOUND`）。不检查签发策略。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`。

    Args:
        project_id (str):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelKeyModelList]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: str,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelKeyModelList]]:
    """ 模型 API Key 可用的模型

     调用者在指定项目中经模型 API Key（虚拟 Key）能使用的模型：项目可用的已发布路由组的对外模型名，按客户端协议列出
    （`anthropic` 为 Anthropic Messages，`responses` 为 OpenAI Responses，`chat` 为 Chat
    Completions；能经协议转换使用的也列出，
    与实例经模型网关得到的列表相同规则）。只读元数据，不含连接、账户与凭据。桌面端本地模式据此为 Claude Code / Codex 写入
    模型列表（D-098）。`project_id` 必填，调用者必须是该项目的成员（否则 `NOT_FOUND`）。不检查签发策略。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`。

    Args:
        project_id (str):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelKeyModelList]
     """


    return sync_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: str,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelKeyModelList]]:
    """ 模型 API Key 可用的模型

     调用者在指定项目中经模型 API Key（虚拟 Key）能使用的模型：项目可用的已发布路由组的对外模型名，按客户端协议列出
    （`anthropic` 为 Anthropic Messages，`responses` 为 OpenAI Responses，`chat` 为 Chat
    Completions；能经协议转换使用的也列出，
    与实例经模型网关得到的列表相同规则）。只读元数据，不含连接、账户与凭据。桌面端本地模式据此为 Claude Code / Codex 写入
    模型列表（D-098）。`project_id` 必填，调用者必须是该项目的成员（否则 `NOT_FOUND`）。不检查签发策略。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`。

    Args:
        project_id (str):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelKeyModelList]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: str,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelKeyModelList]]:
    """ 模型 API Key 可用的模型

     调用者在指定项目中经模型 API Key（虚拟 Key）能使用的模型：项目可用的已发布路由组的对外模型名，按客户端协议列出
    （`anthropic` 为 Anthropic Messages，`responses` 为 OpenAI Responses，`chat` 为 Chat
    Completions；能经协议转换使用的也列出，
    与实例经模型网关得到的列表相同规则）。只读元数据，不含连接、账户与凭据。桌面端本地模式据此为 Claude Code / Codex 写入
    模型列表（D-098）。`project_id` 必填，调用者必须是该项目的成员（否则 `NOT_FOUND`）。不检查签发策略。
    错误码：`INVALID_ARGUMENT`、`NOT_FOUND`。

    Args:
        project_id (str):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelKeyModelList]
     """


    return (await asyncio_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
