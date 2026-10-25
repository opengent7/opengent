from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_version import AgentVersion
from ...models.error_body import ErrorBody
from ...models.fetch_agent_artifacts_request import FetchAgentArtifactsRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    agent: str,
    version: str,
    *,
    body: FetchAgentArtifactsRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/agents/{agent}/versions/{version}:fetch".format(agent=agent,version=version,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentVersion, ErrorBody]]:
    if response.status_code == 202:
        response_202 = AgentVersion.from_dict(response.json())



        return response_202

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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AgentVersion, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    agent: str,
    version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchAgentArtifactsRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentVersion, ErrorBody]]:
    """ 拉取制品

     超级管理员（需求文档 §9.3，plan-execution-runtime.md 6.1）。把指定平台（默认 `linux-x64` 与 `linux-arm64`）置为等待拉取，
    平台在控制面进程内从 npm 源（部署配置 `agents.npm_registry`）组装制品：主包与匹配平台的依赖，逐个校验 `dist.integrity`，
    不执行安装脚本；完成后按 SHA-256 存入对象存储。已就绪或正在拉取的平台只有 `force` 时重新拉取。只支持 npm 来源的内置 Agent，
    其他 Agent 用手动上传。进度见版本的 `artifacts`。平台开关 `fetch_verified_only` 打开时只允许已验证（`verified`、`published`、
    `deprecated`）的版本（第 252 项）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（平台）、
    `INVALID_STATE`（ACP Agent、没有 npm 来源、版本已拉黑、`fetch_verified_only` 时版本未验证）、`UNAVAILABLE`（未配置对象存储）。

    Args:
        agent (str):  Example: claude-code.
        version (str):  Example: 2.1.300.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (FetchAgentArtifactsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentVersion, ErrorBody]]
     """


    kwargs = _get_kwargs(
        agent=agent,
version=version,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    agent: str,
    version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchAgentArtifactsRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentVersion, ErrorBody]]:
    """ 拉取制品

     超级管理员（需求文档 §9.3，plan-execution-runtime.md 6.1）。把指定平台（默认 `linux-x64` 与 `linux-arm64`）置为等待拉取，
    平台在控制面进程内从 npm 源（部署配置 `agents.npm_registry`）组装制品：主包与匹配平台的依赖，逐个校验 `dist.integrity`，
    不执行安装脚本；完成后按 SHA-256 存入对象存储。已就绪或正在拉取的平台只有 `force` 时重新拉取。只支持 npm 来源的内置 Agent，
    其他 Agent 用手动上传。进度见版本的 `artifacts`。平台开关 `fetch_verified_only` 打开时只允许已验证（`verified`、`published`、
    `deprecated`）的版本（第 252 项）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（平台）、
    `INVALID_STATE`（ACP Agent、没有 npm 来源、版本已拉黑、`fetch_verified_only` 时版本未验证）、`UNAVAILABLE`（未配置对象存储）。

    Args:
        agent (str):  Example: claude-code.
        version (str):  Example: 2.1.300.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (FetchAgentArtifactsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentVersion, ErrorBody]
     """


    return sync_detailed(
        agent=agent,
version=version,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    agent: str,
    version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchAgentArtifactsRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentVersion, ErrorBody]]:
    """ 拉取制品

     超级管理员（需求文档 §9.3，plan-execution-runtime.md 6.1）。把指定平台（默认 `linux-x64` 与 `linux-arm64`）置为等待拉取，
    平台在控制面进程内从 npm 源（部署配置 `agents.npm_registry`）组装制品：主包与匹配平台的依赖，逐个校验 `dist.integrity`，
    不执行安装脚本；完成后按 SHA-256 存入对象存储。已就绪或正在拉取的平台只有 `force` 时重新拉取。只支持 npm 来源的内置 Agent，
    其他 Agent 用手动上传。进度见版本的 `artifacts`。平台开关 `fetch_verified_only` 打开时只允许已验证（`verified`、`published`、
    `deprecated`）的版本（第 252 项）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（平台）、
    `INVALID_STATE`（ACP Agent、没有 npm 来源、版本已拉黑、`fetch_verified_only` 时版本未验证）、`UNAVAILABLE`（未配置对象存储）。

    Args:
        agent (str):  Example: claude-code.
        version (str):  Example: 2.1.300.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (FetchAgentArtifactsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentVersion, ErrorBody]]
     """


    kwargs = _get_kwargs(
        agent=agent,
version=version,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    agent: str,
    version: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchAgentArtifactsRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentVersion, ErrorBody]]:
    """ 拉取制品

     超级管理员（需求文档 §9.3，plan-execution-runtime.md 6.1）。把指定平台（默认 `linux-x64` 与 `linux-arm64`）置为等待拉取，
    平台在控制面进程内从 npm 源（部署配置 `agents.npm_registry`）组装制品：主包与匹配平台的依赖，逐个校验 `dist.integrity`，
    不执行安装脚本；完成后按 SHA-256 存入对象存储。已就绪或正在拉取的平台只有 `force` 时重新拉取。只支持 npm 来源的内置 Agent，
    其他 Agent 用手动上传。进度见版本的 `artifacts`。平台开关 `fetch_verified_only` 打开时只允许已验证（`verified`、`published`、
    `deprecated`）的版本（第 252 项）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（平台）、
    `INVALID_STATE`（ACP Agent、没有 npm 来源、版本已拉黑、`fetch_verified_only` 时版本未验证）、`UNAVAILABLE`（未配置对象存储）。

    Args:
        agent (str):  Example: claude-code.
        version (str):  Example: 2.1.300.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (FetchAgentArtifactsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentVersion, ErrorBody]
     """


    return (await asyncio_detailed(
        agent=agent,
version=version,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
