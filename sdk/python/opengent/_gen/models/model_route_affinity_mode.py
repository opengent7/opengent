from enum import Enum


class ModelRouteAffinityMode(str, Enum):
    AUTO = "auto"
    OFF = "off"
    SESSION = "session"
    STRICT = "strict"
    TURN = "turn"

    def __str__(self) -> str:
        return str(self.value)
