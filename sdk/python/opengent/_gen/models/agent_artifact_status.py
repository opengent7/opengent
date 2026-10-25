from enum import Enum


class AgentArtifactStatus(str, Enum):
    FAILED = "failed"
    FETCHING = "fetching"
    PENDING = "pending"
    READY = "ready"

    def __str__(self) -> str:
        return str(self.value)
