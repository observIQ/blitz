"""A Blitz plugin that uses gRPC and no SDK. docs/PLUGIN_AUTHORING.md explains it."""

import os
import sys
import threading
from concurrent import futures

import grpc
from blitz.plugin.v1 import plugin_pb2, plugin_pb2_grpc
from grpc_health.v1 import health, health_pb2, health_pb2_grpc
from opentelemetry.proto.logs.v1.logs_pb2 import ResourceLogs

LOGS = "type.googleapis.com/opentelemetry.proto.logs.v1.ResourceLogs"


class Hello(plugin_pb2_grpc.PluginServiceServicer):
    def Describe(self, request, context):
        return plugin_pb2.DescribeResponse(
            interface_versions=[1], name="hello", version="1.0.0", producer={"type_urls": [LOGS]}
        )

    def Initialize(self, request, context):
        self.use(request.environment_context.environment, context)
        return plugin_pb2.InitializeResponse()

    def OnEnvironmentChange(self, request, context):
        self.use(request.environment_context.environment, context)
        return plugin_pb2.OnEnvironmentChangeResponse()

    def use(self, environment, context):
        if environment.schema_version != 1:
            context.abort(grpc.StatusCode.FAILED_PRECONDITION, "this plugin reads environments of version 1")
        self.hosts = [system.hostname for system in environment.systems]

    def Generate(self, request, context):
        tick = request.tick
        host = self.hosts[tick.index % len(self.hosts)]
        logs = ResourceLogs()
        for key, value in (("host.name", host), ("telemetry.source", "hello")):
            logs.resource.attributes.add(key=key).value.string_value = value
        line = logs.scope_logs.add().log_records.add(time_unix_nano=tick.time.ToNanoseconds())
        line.body.string_value = f"hello from {host}"
        answer = plugin_pb2.GenerateResponse()
        answer.records.add().payload.Pack(logs)
        yield answer


def main():
    if os.environ.get("BLITZ_PLUGIN") is None:
        sys.exit("This is a Blitz plugin. Blitz starts it.")
    server = grpc.server(
        futures.ThreadPoolExecutor(), options=[("grpc.max_receive_message_length", 64 << 20)]
    )
    plugin_pb2_grpc.add_PluginServiceServicer_to_server(Hello(), server)
    healthy = health.HealthServicer()
    healthy.set("plugin", health_pb2.HealthCheckResponse.SERVING)
    health_pb2_grpc.add_HealthServicer_to_server(healthy, server)

    address = os.path.join(os.environ["PLUGIN_UNIX_SOCKET_DIR"], "hello")
    server.add_insecure_port(f"unix:{address}")
    server.start()
    print(f"1|1|unix|{address}|grpc", flush=True)

    if os.environ.get("BLITZ_PLUGIN_STDIN") == "held":
        while os.read(0, 4096):
            pass
    else:
        threading.Event().wait()
    server.stop(grace=1).wait()


if __name__ == "__main__":
    main()
