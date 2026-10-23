from enum import Enum


class InstanceSandboxWake(str, Enum):
    COLD = "cold"
    WARM = "warm"

    def __str__(self) -> str:
        return str(self.value)
