from enum import Enum


class AgentPluginMode(str, Enum):
    DEFAULT = "default"
    DISABLED = "disabled"
    OPTIONAL = "optional"

    def __str__(self) -> str:
        return str(self.value)
