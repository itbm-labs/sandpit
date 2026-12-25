from enum import StrEnum


class EventSinkProtocol(StrEnum):
    EVENT_SINK_PROTOCOL_GRPC = "grpc"
    EVENT_SINK_PROTOCOL_HTTPJSON = "http/json"
    EVENT_SINK_PROTOCOL_HTTP_PROTOBUF = "http/protobuf"

    def __str__(self) -> str:
        return str(self.value)
