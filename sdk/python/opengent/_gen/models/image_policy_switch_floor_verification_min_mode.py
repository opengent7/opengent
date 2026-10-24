from enum import Enum


class ImagePolicySwitchFloorVerificationMinMode(str, Enum):
    EVERY_BUILD = "every_build"
    FIRST_BUILD_PER_REVISION = "first_build_per_revision"
    NEVER = "never"

    def __str__(self) -> str:
        return str(self.value)
