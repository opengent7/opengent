from enum import Enum


class ModelGatewayProviderEffortRounding(str, Enum):
    DOWN = "down"
    INHERIT = "inherit"
    UP = "up"

    def __str__(self) -> str:
        return str(self.value)
