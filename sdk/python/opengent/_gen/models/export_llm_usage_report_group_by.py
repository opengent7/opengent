from enum import Enum


class ExportLlmUsageReportGroupBy(str, Enum):
    DAY = "day"
    MEMBER = "member"
    MODEL = "model"
    PROJECT = "project"
    PROVIDER = "provider"
    ROUTE_GROUP = "route_group"

    def __str__(self) -> str:
        return str(self.value)
