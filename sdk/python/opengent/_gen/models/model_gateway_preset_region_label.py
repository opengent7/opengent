from enum import Enum


class ModelGatewayPresetRegionLabel(str, Enum):
    PLAN = "plan"
    REGION = "region"

    def __str__(self) -> str:
        return str(self.value)
