from enum import Enum


class ModelGatewayModelPricingBillingMode(str, Enum):
    PER_REQUEST = "per_request"
    RATIO = "ratio"

    def __str__(self) -> str:
        return str(self.value)
