from enum import Enum


class ImagePolicySwitchesBlockedRuntimeAction(str, Enum):
    FALLBACK = "fallback"
    STAY = "stay"

    def __str__(self) -> str:
        return str(self.value)
