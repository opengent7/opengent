from enum import Enum


class ModelRouteStrategy(str, Enum):
    CHEAPEST = "cheapest"
    DRAIN = "drain"
    FASTEST = "fastest"
    FREE_CHEAPEST = "free_cheapest"
    FREE_FIRST = "free_first"
    LEAST_USED = "least_used"
    MANUAL = "manual"
    ORDER = "order"
    ROTATE = "rotate"
    SMALL_CONTEXT_FIRST = "small_context_first"
    WEIGHTED = "weighted"

    def __str__(self) -> str:
        return str(self.value)
