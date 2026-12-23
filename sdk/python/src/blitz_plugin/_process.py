"""The process side: what hashicorp/go-plugin expects of a plugin that is not in Go.

The protocol is in go-plugin's docs/guide-plugin-write-non-go.md, server.go and
internal/plugin/*.proto.
"""

import io
import json
import logging
import os
import queue
import secrets
import select
import signal
import sys
import tempfile
import threading
import time
from collections.abc import Iterator
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager, nullcontext
from datetime import UTC, datetime
from typing import Any
from urllib.parse import quote

import grpc
from grpc_health.v1 import health, health_pb2, health_pb2_grpc

from blitz_plugin._plugin import Plugin
from blitz_plugin._service import Service
from blitz_plugin.proto.blitz.plugin.v1.plugin_pb2_grpc import add_PluginServiceServicer_to_server

_logger = logging.getLogger("blitz_plugin")

_SERVER_OPTIONS = [
    ("grpc.max_receive_message_length", 64 << 20),
    ("grpc.so_reuseport", 0),  # Or a port that another plugin has would look free.
]
# One thread stays with the standard output stream, and five capabilities have at
# most one call each. The rest is for health checks and for calls that Blitz has
# given up on but that have not ended yet.
_THREADS = 16
# How long Blitz may take to connect after the handshake.
_CONNECT_TIMEOUT = 120.0
# Blitz kills a plugin two seconds after it has asked it to exit. The calls that
# still run get the first of these, and everything together gets the second.
_CALL_GRACE = 0.5
_EXIT_GRACE = 1.7


def serve(plugin: Plugin) -> None:
    """Run a plugin until Blitz stops it. Call it once, from the main thread."""
    if "PLUGIN_PROTOCOL_VERSIONS" not in os.environ:
        sys.exit("This program is a Blitz plugin. Blitz starts it, so it does nothing by itself.")
    if os.environ.get("PLUGIN_CLIENT_CERT"):
        # gRPC for Python cannot use the P-521 certificates that go-plugin makes.
        sys.exit("The host asks for go-plugin's AutoMTLS, which the Python SDK does not support.")
    handshake = _take_stdout()
    _configure_logging()
    service = Service(plugin)

    exits: queue.SimpleQueue[str] = queue.SimpleQueue()  # Its put is safe in a signal handler.
    closing = threading.Event()
    # Blitz stops its plugins in order, so a Ctrl-C in its terminal is not for them.
    signal.signal(signal.SIGINT, lambda *_: None)
    signal.signal(signal.SIGTERM, lambda *_: exits.put("it was terminated"))
    watchdog = threading.Timer(_CONNECT_TIMEOUT, exits.put, ["Blitz did not connect"])
    watchdog.daemon = True
    if os.environ.get("BLITZ_PLUGIN_STDIN") == "held":
        threading.Thread(target=_wait_for_end_of_input, args=[exits], daemon=True).start()

    executor = ThreadPoolExecutor(_THREADS, thread_name_prefix="blitz-plugin")
    server = grpc.server(executor, options=_SERVER_OPTIONS)
    add_PluginServiceServicer_to_server(service, server)  # type: ignore[no-untyped-call]
    _add_go_plugin_services(server, watchdog, exits, closing)
    with _listen(server, dict(os.environ), windows=sys.platform == "win32") as address:
        server.start()
        watchdog.start()
        # Core protocol version, application protocol version, address, protocol.
        os.write(handshake, f"1|1|{address}|grpc\n".encode())
        os.close(handshake)

        _logger.debug("exiting because %s", exits.get())
        deadline = time.monotonic() + _EXIT_GRACE
        watchdog.cancel()
        closing.set()
        server.stop(_CALL_GRACE).wait(2 * _CALL_GRACE)
        _drop_unread_output()
        ended = threading.Event()

        def close() -> None:
            if service.close(_CALL_GRACE):
                ended.set()

        # In a thread of its own, because the plugin's stop() may hang.
        closer = threading.Thread(target=close, daemon=True)
        closer.start()
        closer.join(max(0, deadline - time.monotonic()))
    if not ended.is_set():
        # Python would wait for the thread of the call, maybe forever.
        _logger.warning("exiting with a call still running")
        logging.shutdown()
        os._exit(1)


def _wait_for_end_of_input(exits: "queue.SimpleQueue[str]") -> None:
    """Wait until Blitz lets go of standard input, which it also does by dying.

    A host that does not say that it holds standard input open may give an empty one.
    """
    # Not through sys.stdin, whose lock would break the exit of Python.
    while os.read(0, 4096):
        pass  # pragma: no cover - safety net: Blitz writes nothing.
    exits.put("Blitz closed standard input")


def _drop_unread_output() -> None:
    """If Blitz has died, let output go nowhere, so that a print in stop() does not fail."""
    if not hasattr(select, "poll"):
        return  # pragma: no cover - Windows ends the plugin together with Blitz.
    poll = select.poll()
    poll.register(2, 0)  # Errors are always reported.
    if poll.poll(0):
        null = os.open(os.devnull, os.O_WRONLY)
        os.dup2(null, 1)
        os.dup2(null, 2)
        os.close(null)


def _take_stdout() -> int:
    """Return a descriptor for the handshake, and send all other output to standard error.

    Blitz reads the first line on standard output as the handshake. It logs
    standard error. Replacing the descriptor also covers output of C libraries and
    of child processes.
    """
    handshake = os.dup(1)
    os.dup2(2, 1)
    if isinstance(sys.stdout, io.TextIOWrapper):
        # This also writes out what was printed before, to standard error.
        sys.stdout.reconfigure(line_buffering=True, errors="backslashreplace")
    return handshake


class _HclogFormatter(logging.Formatter):
    """Formats messages as go-plugin parses them, so that they keep their level."""

    def format(self, record: logging.LogRecord) -> str:
        levels = ((logging.ERROR, "error"), (logging.WARNING, "warn"), (logging.INFO, "info"))
        entry = {
            "@level": next((name for level, name in levels if record.levelno >= level), "debug"),
            "@message": super().format(record),
            "@timestamp": datetime.fromtimestamp(record.created, UTC).isoformat(timespec="microseconds"),
            "logger": record.name,
        }
        return json.dumps(entry)


def _configure_logging() -> None:
    root = logging.getLogger()
    if root.handlers:
        return  # The author has set it up.
    handler = logging.StreamHandler()
    handler.setFormatter(_HclogFormatter())
    root.addHandler(handler)
    root.setLevel(logging.INFO)


def _add_go_plugin_services(
    server: Any, watchdog: threading.Timer, exits: "queue.SimpleQueue[str]", closing: threading.Event
) -> None:
    """Add what go-plugin calls by itself.

    Its messages are empty here, so there is no need for its generated code. The
    third service, GRPCBroker, is for plugins that call back into the host. It is
    left out, which go-plugin accepts.
    """
    checks = health.HealthServicer()
    checks.set("plugin", health_pb2.HealthCheckResponse.SERVING)
    health_pb2_grpc.add_HealthServicer_to_server(checks, server)

    def shutdown(request: bytes, context: Any) -> bytes:
        exits.put("Blitz asked for it")
        return b""

    def stream_stdio(request: bytes, context: Any) -> Iterator[bytes]:
        # Blitz keeps this stream open as long as it lives. It stays empty, since
        # all output goes to the real standard error.
        watchdog.cancel()
        if not context.add_callback(lambda: exits.put("Blitz is gone")):
            exits.put("Blitz is gone")  # pragma: no cover - safety net: it left before this line.
        closing.wait()
        return iter(())

    server.add_generic_rpc_handlers(
        (
            grpc.method_handlers_generic_handler(
                "plugin.GRPCController", {"Shutdown": grpc.unary_unary_rpc_method_handler(shutdown)}
            ),
            grpc.method_handlers_generic_handler(
                "plugin.GRPCStdio", {"StreamStdio": grpc.unary_stream_rpc_method_handler(stream_stdio)}
            ),
        )
    )


@contextmanager
def _listen(server: Any, env: dict[str, str], *, windows: bool) -> Iterator[str]:
    """Bind the server and return the address in the form of the handshake."""
    if windows:  # go-plugin has no Unix sockets there.
        yield f"tcp|127.0.0.1:{_bind_port(server, env)}"
        return
    given = env.get("PLUGIN_UNIX_SOCKET_DIR")
    with nullcontext(given) if given else tempfile.TemporaryDirectory(prefix="blitz-") as directory:
        # Either directory is open to this user only. Blitz makes sure that the
        # one it gives leaves room for a name of 16 characters.
        path = os.path.join(directory, f"plugin{secrets.token_hex(4)}")
        server.add_insecure_port(f"unix:{quote(path)}")
        yield f"unix|{path}"


def _bind_port(server: Any, env: dict[str, str]) -> int:
    low, high = int(env.get("PLUGIN_MIN_PORT") or 0), int(env.get("PLUGIN_MAX_PORT") or 0)
    for port in range(low, high + 1):
        try:
            return int(server.add_insecure_port(f"127.0.0.1:{port}"))
        except RuntimeError:
            continue  # Another program has it.
    raise RuntimeError(f"no free port from {low} to {high}")
