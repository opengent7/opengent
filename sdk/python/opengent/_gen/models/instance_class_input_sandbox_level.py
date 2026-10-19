from enum import Enum


class InstanceClassInputSandboxLevel(str, Enum):
    GVISOR = "gvisor"
    KATA = "kata"
    STANDARD = "standard"

    def __str__(self) -> str:
        return str(self.value)
