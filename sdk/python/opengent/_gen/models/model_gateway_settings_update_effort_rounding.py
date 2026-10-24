from enum import Enum


class ModelGatewaySettingsUpdateEffortRounding(str, Enum):
    DOWN = "down"
    UP = "up"

    def __str__(self) -> str:
        return str(self.value)
