from enum import StrEnum


class BackendInfoKind(StrEnum):
    BACKEND_INFO_KIND_GVISOR = "gvisor"
    BACKEND_INFO_KIND_MICROVM = "microvm"
    BACKEND_INFO_KIND_PLUGIN = "plugin"

    def __str__(self) -> str:
        return str(self.value)
