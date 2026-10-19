from enum import Enum


class NodeStatus(str, Enum):
    NOT_READY = "not_ready"
    PENDING = "pending"
    READY = "ready"

    def __str__(self) -> str:
        return str(self.value)
