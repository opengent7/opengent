from enum import Enum


class GetUsageReportGroupBy(str, Enum):
    INSTANCE = "instance"
    INSTANCE_CLASS = "instance_class"
    MEMBER = "member"
    PROJECT = "project"
    TARGET = "target"

    def __str__(self) -> str:
        return str(self.value)
