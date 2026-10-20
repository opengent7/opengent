from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_version import AgentVersion
from ...models.create_agent_version_request import CreateAgentVersionRequest
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    agent: str,
    *,
    body: CreateAgentVersionRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/agents/{agent}/versions".format(agent=agent,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentVersion, ErrorBody]]:
    if response.status_code == 201:
        response_201 = AgentVersion.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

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
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateAgentVersionRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentVersion, ErrorBody]]:
    """ 手动添加版本

     超级管理员，新版本状态为 `discovered`。内置 Agent 的 CLI 预装在 Runtime 镜像里，这里只登记版本，不接受 `packages`；
    ACP Agent（`kind=acp`）的版本必须用 `packages` 固定制品（npm 规格与 `dist.integrity`，或 binary 下载地址与 sha256），
    之后沿用 verify → publish → block
    流程。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（含制品校验失败）、`CONFLICT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateAgentVersionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentVersion, ErrorBody]]
     """


    kwargs = _get_kwargs(
        agent=agent,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateAgentVersionRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentVersion, ErrorBody]]:
    """ 手动添加版本

     超级管理员，新版本状态为 `discovered`。内置 Agent 的 CLI 预装在 Runtime 镜像里，这里只登记版本，不接受 `packages`；
    ACP Agent（`kind=acp`）的版本必须用 `packages` 固定制品（npm 规格与 `dist.integrity`，或 binary 下载地址与 sha256），
    之后沿用 verify → publish → block
    流程。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（含制品校验失败）、`CONFLICT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateAgentVersionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentVersion, ErrorBody]
     """


    return sync_detailed(
        agent=agent,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateAgentVersionRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentVersion, ErrorBody]]:
    """ 手动添加版本

     超级管理员，新版本状态为 `discovered`。内置 Agent 的 CLI 预装在 Runtime 镜像里，这里只登记版本，不接受 `packages`；
    ACP Agent（`kind=acp`）的版本必须用 `packages` 固定制品（npm 规格与 `dist.integrity`，或 binary 下载地址与 sha256），
    之后沿用 verify → publish → block
    流程。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（含制品校验失败）、`CONFLICT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateAgentVersionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentVersion, ErrorBody]]
     """


    kwargs = _get_kwargs(
        agent=agent,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateAgentVersionRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentVersion, ErrorBody]]:
    """ 手动添加版本

     超级管理员，新版本状态为 `discovered`。内置 Agent 的 CLI 预装在 Runtime 镜像里，这里只登记版本，不接受 `packages`；
    ACP Agent（`kind=acp`）的版本必须用 `packages` 固定制品（npm 规格与 `dist.integrity`，或 binary 下载地址与 sha256），
    之后沿用 verify → publish → block
    流程。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（含制品校验失败）、`CONFLICT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateAgentVersionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentVersion, ErrorBody]
     """


    return (await asyncio_detailed(
        agent=agent,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
