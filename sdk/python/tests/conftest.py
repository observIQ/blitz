import json
import os
import shutil
import socket
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Iterator
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from typing import Any

import grpc
import pytest

from blitz_plugin import Plugin, Record, environment_pb2
from blitz_plugin import plugin_pb2 as pb
from blitz_plugin._service import Service
from blitz_plugin.proto.blitz.plugin.v1.plugin_pb2_grpc import (
    PluginServiceStub,
    add_PluginServiceServicer_to_server,
)

TESTS = Path(__file__).parent
LIMIT = 64 << 20
CHANNEL_OPTIONS = [("grpc.max_receive_message_length", LIMIT), ("grpc.max_send_message_length", -1)]
TIMEOUT = 20.0


def eventually(condition: Callable[[], Any], what: str) -> None:
    deadline = time.monotonic() + TIMEOUT
    while not condition():
        assert time.monotonic() < deadline, f"timed out waiting until {what}"
        threading.Event().wait(0.01)


def environment_context(*hostnames: str, revision: int = 1) -> pb.EnvironmentContext:
    systems = [environment_pb2.System(hostname=name) for name in hostnames or ("web-01", "web-02", "db-01")]
    users = [environment_pb2.User(username=name) for name in ("jsmith", "mgarcia", "wchen")]
    return pb.EnvironmentContext(
        environment=environment_pb2.Environment(schema_version=1, systems=systems, users=users),
        revision=revision,
    )


def initialize_request(seed: int = 7, **config: Any) -> pb.InitializeRequest:
    request = pb.InitializeRequest(environment_context=environment_context(), seed=seed)
    request.config.update(config)
    return request


def tick(index: int = 0) -> pb.GenerateRequest:
    request = pb.GenerateRequest()
    request.tick.index = index
    request.tick.time.FromNanoseconds(1_700_000_000_123_456_789 + index)
    return request


class Client:
    """Calls a plugin, wherever it runs."""

    def __init__(self, channel: grpc.Channel) -> None:
        self.channel = channel
        self._stub: Any = PluginServiceStub(channel)  # type: ignore[no-untyped-call]

    def __getattr__(self, method: str) -> Callable[..., Any]:
        call = getattr(self._stub, method)
        return lambda request, **options: call(request, **{"timeout": TIMEOUT, **options})

    def records(self, request: pb.GenerateRequest, **options: Any) -> list[Record]:
        return [record for part in self.Generate(request, **options) for record in part.records]


@pytest.fixture
def connect() -> Iterator[Callable[[Plugin], Client]]:
    """Serves a plugin in this process, without go-plugin."""
    closers: list[Callable[[], Any]] = []

    def start(plugin: Plugin) -> Client:
        server = grpc.server(ThreadPoolExecutor(16))
        add_PluginServiceServicer_to_server(Service(plugin), server)  # type: ignore[no-untyped-call]
        port = server.add_insecure_port("127.0.0.1:0")
        server.start()
        channel = grpc.insecure_channel(f"127.0.0.1:{port}", CHANNEL_OPTIONS)
        closers.extend((channel.close, lambda: server.stop(None).wait()))
        return Client(channel)

    yield start
    for close in closers:
        close()


@pytest.fixture(scope="session")
def build(tmp_path_factory: pytest.TempPathFactory) -> Callable[[str], Path]:
    """Compiles a program in hosts/, or a package of Blitz.

    The ones in hosts/ belong to no Go package, but use Blitz's go.mod.
    """
    if shutil.which("go") is None:
        if os.environ.get("CI"):
            pytest.fail("the end-to-end tests need Go")
        pytest.skip("the end-to-end tests need Go")
    directory = tmp_path_factory.mktemp("hosts")

    def run(name: str) -> Path:
        source = name if name.startswith(".") else f"{name}.go"
        program = directory / Path(name).name
        subprocess.run(["go", "build", "-o", program, source], cwd=TESTS / "hosts", check=True)
        return program

    return run


def free_port() -> int:
    with socket.create_server(("127.0.0.1", 0)) as server:
        port: int = server.getsockname()[1]
    return port


def run_blitz(build: Callable[[str], Path], directory: Path) -> subprocess.CompletedProcess[str]:
    """Runs the real command with the config.yaml in a directory, for two records."""
    # The configuration sets no end, and its port for metrics may be taken.
    flags = ["--config", "config.yaml", "--generator-count", "2", "--metrics-port", str(free_port())]
    command = [str(build("../../../../cmd/blitz")), *flags]
    return subprocess.run(command, cwd=directory, capture_output=True, text=True, timeout=120)


@pytest.fixture(scope="session")
def host_program(build: Callable[[str], Path]) -> Path:
    return build("goplugin")


class Hosted:
    """A plugin that runs as a process of its own, under a plain go-plugin client."""

    def __init__(
        self, host: Path, command: list[str], flags: list[str], env: dict[str, str], *, measured: bool
    ) -> None:
        passed = [
            *env,
            "PATH",
            "HOME",
            "TMPDIR",
            *(name for name in os.environ if measured and name.startswith("COVERAGE_")),
        ]
        self.process = subprocess.Popen(
            [host, *flags, "-env", ",".join(passed), "--", *command],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env={**os.environ, **env},
            text=True,
        )
        self.log: list[dict[str, Any]] = []
        self._reader = threading.Thread(target=self._read_log)
        self._reader.start()
        self.ready = self._event()
        self.end: dict[str, Any] | None = None if "address" in self.ready else self.ready

    def _event(self) -> dict[str, Any]:
        assert self.process.stdout is not None
        event: dict[str, Any] = json.loads(self.process.stdout.readline())
        return event

    def _read_log(self) -> None:
        assert self.process.stderr is not None
        for line in self.process.stderr:
            self.log.append(json.loads(line))

    def messages(self, level: str | None = None) -> list[str]:
        """What the plugin wrote to its standard error, as go-plugin passes it on."""
        return [
            entry["@message"]
            for entry in list(self.log)
            if entry["@module"] == f"go-plugin.{Path(sys.executable).name}"
            and level in (None, entry["@level"])
        ]

    @property
    def pid(self) -> int:
        pid: int = self.ready["pid"]
        return pid

    def connect(self) -> Client:
        return Client(grpc.insecure_channel(self.ready["address"], CHANNEL_OPTIONS))

    def stop(self) -> dict[str, Any]:
        """End the plugin the way go-plugin does, and return how that went."""
        assert self.process.stdin is not None and self.process.stdout is not None
        self.process.stdin.close()
        if self.end is None:
            self.end = self._event()
        self.close()
        return self.end

    def close(self) -> None:
        """Clean up. The plugin may outlive the host if a test killed that."""
        assert self.process.stdin is not None and self.process.stdout is not None
        self.process.stdin.close()
        self.process.wait(TIMEOUT)
        self._reader.join(TIMEOUT)
        self.process.stdout.close()
        assert self.process.stderr is not None
        self.process.stderr.close()


@pytest.fixture
def host(host_program: Path) -> Iterator[Callable[..., Hosted]]:
    """Runs a plugin under a plain go-plugin client."""
    started: list[Hosted] = []

    def start(
        *command: str | Path,
        flags: tuple[str, ...] = (),
        starts: bool = True,
        interpreter: tuple[str, ...] = (sys.executable,),
        **env: str,
    ) -> Hosted:
        # go-plugin kills a plugin that does not start, maybe while it saves its coverage.
        hosted = Hosted(host_program, [*interpreter, *map(str, command)], list(flags), env, measured=starts)
        started.append(hosted)
        return hosted

    yield start
    for hosted in started:
        hosted.close()
