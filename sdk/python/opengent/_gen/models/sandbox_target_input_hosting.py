from enum import Enum


class SandboxTargetInputHosting(str, Enum):
    SAAS = "saas"
    SELF_HOSTED = "self-hosted"

    def __str__(self) -> str:
        return str(self.value)
