from enum import Enum


class CreateModelRouteGroupRequestStrategy(str, Enum):
    ORDER = "order"

    def __str__(self) -> str:
        return str(self.value)
