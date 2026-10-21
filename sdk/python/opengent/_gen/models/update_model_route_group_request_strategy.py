from enum import Enum


class UpdateModelRouteGroupRequestStrategy(str, Enum):
    ORDER = "order"
    WEIGHTED = "weighted"

    def __str__(self) -> str:
        return str(self.value)
