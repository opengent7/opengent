from enum import Enum


class RelayCertRenewalStatus(str, Enum):
    APPROVED = "approved"
    ISSUED = "issued"
    PENDING = "pending"
    REJECTED = "rejected"

    def __str__(self) -> str:
        return str(self.value)
