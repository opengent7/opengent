from enum import Enum


class ModelGatewaySettingsEffortRounding(str, Enum):
    DOWN = "down"
    UP = "up"

    def __str__(self) -> str:
        return str(self.value)
