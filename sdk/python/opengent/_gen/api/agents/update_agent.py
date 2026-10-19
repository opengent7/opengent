from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_definition import AgentDefinition
from ...models.error_body import ErrorBody
from ...models.update_agent_request import UpdateAgentRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    agent: str,
    *,
    body: UpdateAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/agents/{agent}".format(agent=agent,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentDefinition, ErrorBody]]:
    if response.status_code == 200:
        response_200 = AgentDefinition.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AgentDefinition, ErrorBody]]:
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
    body: UpdateAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentDefinition, ErrorBody]]:
    """ 修改 Agent 定义

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateAgentRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentDefinition, ErrorBody]]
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
    body: UpdateAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentDefinition, ErrorBody]]:
    """ 修改 Agent 定义

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateAgentRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentDefinition, ErrorBody]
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
    body: UpdateAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentDefinition, ErrorBody]]:
    """ 修改 Agent 定义

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateAgentRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentDefinition, ErrorBody]]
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
    body: UpdateAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentDefinition, ErrorBody]]:
    """ 修改 Agent 定义

     超级管理员。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        agent (str):  Example: claude-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateAgentRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentDefinition, ErrorBody]
     """


    return (await asyncio_detailed(
        agent=agent,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
