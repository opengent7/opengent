from enum import Enum


class ExportUsageReportGroupBy(str, Enum):
    CUSTOM_IMAGE = "custom_image"
    INSTANCE = "instance"
    INSTANCE_CLASS = "instance_class"
    MEMBER = "member"
    PROJECT = "project"
    TARGET = "target"
    TARGET_SCOPE = "target_scope"

    def __str__(self) -> str:
        return str(self.value)
