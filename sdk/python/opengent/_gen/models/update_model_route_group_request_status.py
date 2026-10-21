from enum import Enum


class UpdateModelRouteGroupRequestStatus(str, Enum):
    DISABLED = "disabled"
    DRAFT = "draft"
    PUBLISHED = "published"

    def __str__(self) -> str:
        return str(self.value)
