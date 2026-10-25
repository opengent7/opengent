from enum import Enum


class AgentArtifactSource(str, Enum):
    FETCH = "fetch"
    UPLOAD = "upload"

    def __str__(self) -> str:
        return str(self.value)
