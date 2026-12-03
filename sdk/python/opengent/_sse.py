"""事件流（GET /events/stream）的解析，见 docs/runtime/spec-instance-state-machine.md"事件流"。"""

from __future__ import annotations

import json
from collections.abc import Iterable, Iterator
from dataclasses import dataclass, field
from typing import Any


@dataclass
class Event:
    """事件流中的一个事件。

    ``type`` 是 instance.updated、instance.warning、operation.updated 或 resync（resync 没有 ``id``）。
    """

    type: str
    data: dict[str, Any] = field(default_factory=dict)
    id: str | None = None


class SSEParser:
    """按行解析 text/event-stream：忽略注释（心跳），按空行分隔事件。"""

    def __init__(self) -> None:
        self._id: str | None = None
        self._type: str | None = None
        self._data: list[str] = []

    def feed(self, line: str) -> Event | None:
        line = line.rstrip("\r")
        if line == "":
            event = None
            if self._type and self._data:
                try:
                    data = json.loads("\n".join(self._data))
                except ValueError:
                    data = {}
                event = Event(self._type, data if isinstance(data, dict) else {}, self._id)
            self._id, self._type, self._data = None, None, []
            return event
        if line.startswith(":"):
            return None
        name, _, value = line.partition(":")
        value = value[1:] if value.startswith(" ") else value
        if name == "id":
            self._id = value
        elif name == "event":
            self._type = value
        elif name == "data":
            self._data.append(value)
        return None


def parse_sse(lines: Iterable[str]) -> Iterator[Event]:
    p = SSEParser()
    for line in lines:
        e = p.feed(line)
        if e is not None:
            yield e
