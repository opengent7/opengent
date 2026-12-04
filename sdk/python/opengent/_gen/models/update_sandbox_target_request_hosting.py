from enum import Enum


class UpdateSandboxTargetRequestHosting(str, Enum):
    SAAS = "saas"
    SELF_HOSTED = "self-hosted"

    def __str__(self) -> str:
        return str(self.value)
