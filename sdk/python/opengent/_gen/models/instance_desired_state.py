from enum import Enum


class InstanceDesiredState(str, Enum):
    HIBERNATED = "hibernated"
    RUNNING = "running"
    STOPPED = "stopped"

    def __str__(self) -> str:
        return str(self.value)
