from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_definition import AgentDefinition
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    agent: str,

) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/agents/{agent}".format(agent=agent,),
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentDefinition, ErrorBody]]:
    if response.status_code == 200:
        response_200 = AgentDefinition.from_dict(response.json())



        return response_200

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

) -> Response[Union[AgentDefinition, ErrorBody]]:
    """ Agent 定义详情

     错误码：`NOT_FOUND`。

    Args:
        agent (str):  Example: claude-code.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentDefinition, ErrorBody]]
     """


    kwargs = _get_kwargs(
        agent=agent,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[AgentDefinition, ErrorBody]]:
    """ Agent 定义详情

     错误码：`NOT_FOUND`。

    Args:
        agent (str):  Example: claude-code.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentDefinition, ErrorBody]
     """


    return sync_detailed(
        agent=agent,
client=client,

    ).parsed

async def asyncio_detailed(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[AgentDefinition, ErrorBody]]:
    """ Agent 定义详情

     错误码：`NOT_FOUND`。

    Args:
        agent (str):  Example: claude-code.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentDefinition, ErrorBody]]
     """


    kwargs = _get_kwargs(
        agent=agent,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[AgentDefinition, ErrorBody]]:
    """ Agent 定义详情

     错误码：`NOT_FOUND`。

    Args:
        agent (str):  Example: claude-code.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentDefinition, ErrorBody]
     """


    return (await asyncio_detailed(
        agent=agent,
client=client,

    )).parsed
