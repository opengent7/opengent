from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.break_glass_grant import BreakGlassGrant
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    grant: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/break-glass-grants/{grant}".format(grant=grant,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    if response.status_code == 200:
        response_200 = BreakGlassGrant.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    """ 查看受控访问授权

     可见范围同列表。错误码：`NOT_FOUND`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[BreakGlassGrant, ErrorBody]]
     """


    kwargs = _get_kwargs(
        grant=grant,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    """ 查看受控访问授权

     可见范围同列表。错误码：`NOT_FOUND`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[BreakGlassGrant, ErrorBody]
     """


    return sync_detailed(
        grant=grant,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[BreakGlassGrant, ErrorBody]]:
    """ 查看受控访问授权

     可见范围同列表。错误码：`NOT_FOUND`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[BreakGlassGrant, ErrorBody]]
     """


    kwargs = _get_kwargs(
        grant=grant,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    grant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[BreakGlassGrant, ErrorBody]]:
    """ 查看受控访问授权

     可见范围同列表。错误码：`NOT_FOUND`。

    Args:
        grant (str):  Example: bkg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[BreakGlassGrant, ErrorBody]
     """


    return (await asyncio_detailed(
        grant=grant,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
