from enum import Enum


class SandboxTemplateStatus(str, Enum):
    BUILDING = "building"
    FAILED = "failed"
    READY = "ready"

    def __str__(self) -> str:
        return str(self.value)
