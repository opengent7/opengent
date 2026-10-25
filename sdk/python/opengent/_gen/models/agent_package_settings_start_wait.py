from enum import Enum


class AgentPackageSettingsStartWait(str, Enum):
    ALWAYS = "always"
    BOUNDED = "bounded"
    NEVER = "never"

    def __str__(self) -> str:
        return str(self.value)
