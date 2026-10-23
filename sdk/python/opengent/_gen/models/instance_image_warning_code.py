from enum import Enum


class InstanceImageWarningCode(str, Enum):
    CUSTOM_IMAGE_UNAVAILABLE = "custom_image_unavailable"

    def __str__(self) -> str:
        return str(self.value)
