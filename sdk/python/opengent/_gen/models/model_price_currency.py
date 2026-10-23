from enum import Enum


class ModelPriceCurrency(str, Enum):
    USD = "USD"

    def __str__(self) -> str:
        return str(self.value)
