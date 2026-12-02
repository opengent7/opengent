from enum import Enum


class SystemStatusItemKey(str, Enum):
    DATABASE = "database"
    EGRESS = "egress"
    IMAGE_BUILD = "image_build"
    MODEL_GATEWAY = "model_gateway"
    OBJECT_STORE = "object_store"
    PLATFORM = "platform"
    POOL_TARGETS = "pool_targets"
    QUEUE = "queue"
    REGISTRY = "registry"
    TARGETS = "targets"
    TUNNEL = "tunnel"

    def __str__(self) -> str:
        return str(self.value)
