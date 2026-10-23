from enum import Enum


class LlmCostTotalCurrency(str, Enum):
    USD = "USD"

    def __str__(self) -> str:
        return str(self.value)
