from enum import Enum


class InstanceAgentVersionChoiceNotAppliedReason(str, Enum):
    CLI_SOURCE_IMAGE = "cli_source_image"
    RUNTIME_UNSUPPORTED = "runtime_unsupported"
    TARGET_UNSUPPORTED = "target_unsupported"

    def __str__(self) -> str:
        return str(self.value)
