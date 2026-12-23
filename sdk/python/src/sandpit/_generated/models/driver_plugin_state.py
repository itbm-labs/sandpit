from enum import StrEnum


class DriverPluginState(StrEnum):
    DRIVER_PLUGIN_STATE_DISABLED = "disabled"
    DRIVER_PLUGIN_STATE_FAILED = "failed"
    DRIVER_PLUGIN_STATE_RUNNING = "running"

    def __str__(self) -> str:
        return str(self.value)
