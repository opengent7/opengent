from enum import Enum


class StreamEventsScope(str, Enum):
    MINE = "mine"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
