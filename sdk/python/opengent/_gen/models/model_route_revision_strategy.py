from enum import Enum


class ModelRouteRevisionStrategy(str, Enum):
    ORDER = "order"

    def __str__(self) -> str:
        return str(self.value)
