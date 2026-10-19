"""契约测试：对运行中的平台执行 sdk/testdata/contract.json 中的用例（AGENTS.md §7）。

需要环境变量 OPENGENT_BASE_URL 与 OPENGENT_CONTRACT_STATE（e2e 状态文件路径，scripts/e2e-m1a.sh 生成）；未设置时跳过。
"""

from __future__ import annotations

import json
import os
from pathlib import Path
from urllib.parse import quote

import pytest

from opengent import APIError, Client, Tokens
from opengent._resources import OPERATIONS

STATE = os.environ.get("OPENGENT_CONTRACT_STATE")
CASES = json.loads((Path(__file__).resolve().parents[2] / "testdata" / "contract.json").read_text())["cases"]
pytestmark = pytest.mark.skipif(
    not STATE or not os.environ.get("OPENGENT_BASE_URL"),
    reason="OPENGENT_CONTRACT_STATE and OPENGENT_BASE_URL are not set",
)
_clients: dict[str, Client] = {}


def _client(who: str, tenant: str | None) -> Client:
    state = json.loads(Path(STATE or "").read_text())
    if tenant == "$tenant":
        tenant = state["tenant"]
    key = f"{who}:{tenant}"
    if key not in _clients:
        c = Client(tenant=tenant, api_key=None)
        c.set_tokens(Tokens(""))  # 不使用环境变量中的 API Key，以用户身份登录
        c.login(state[f"{who}_email"], state[f"{who}_password"])
        _clients[key] = c
    return _clients[key]


@pytest.mark.parametrize("case", CASES, ids=[c["name"] for c in CASES])
def test_contract(case: dict) -> None:
    method, path = OPERATIONS[case["operation"]]
    args = case.get("args") or {}
    for k, v in (args.get("path") or {}).items():
        path = path.replace("{" + k + "}", quote(str(v), safe=""))
    c = _client(case["as"], case.get("tenant"))
    expect = case["expect"]
    if expect.get("ok"):
        out = c.request(method, path, params=args.get("query"), json=args.get("body"))
        for k in expect.get("has", []):
            assert k in out
        return
    with pytest.raises(APIError) as e:
        c.request(method, path, params=args.get("query"), json=args.get("body"))
    assert e.value.code == expect["error"]
    if expect.get("status"):
        assert e.value.status == expect["status"]
