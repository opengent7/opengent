from enum import Enum


class UpdateSandboxTargetRequestDriver(str, Enum):
    DAYTONA = "daytona"
    E2B = "e2b"
    OPENSANDBOX = "opensandbox"
    VERCEL = "vercel"

    def __str__(self) -> str:
        return str(self.value)
