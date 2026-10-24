from enum import Enum


class ModelGatewayBackendCostCostBasis(str, Enum):
    ACTUAL = "actual"
    STANDARD = "standard"

    def __str__(self) -> str:
        return str(self.value)
