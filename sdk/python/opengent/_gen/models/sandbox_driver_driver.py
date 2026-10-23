from enum import Enum


class SandboxDriverDriver(str, Enum):
    DAYTONA = "daytona"
    E2B = "e2b"
    OPENSANDBOX = "opensandbox"
    VERCEL = "vercel"

    def __str__(self) -> str:
        return str(self.value)
