"""Runs plugins as processes, under a plain go-plugin client and under Blitz's own host. See hosts/."""

import json
import os
import re
import signal
import stat
import subprocess
import sys
import tempfile
import time
from collections.abc import Callable, Iterator
from pathlib import Path
from typing import Any

import grpc
import pytest
from conftest import (
    Client,
    Hosted,
    environment_context,
    eventually,
    free_port,
    initialize_request,
    run_blitz,
    tick,
)
from opentelemetry.proto.logs.v1.logs_pb2 import ResourceLogs

import blitz_plugin as blitz
from blitz_plugin import plugin_pb2 as pb

FULL = Path(__file__).parent / "plugins" / "full.py"
READING = "type.googleapis.com/acme.test.v1.Reading"

Host = Callable[..., Hosted]


def body(record: blitz.Record) -> str:
    return blitz.unpack(record, ResourceLogs).scope_logs[0].log_records[0].body.string_value


def started(hosted: "Hosted | Held", directory: Path, **config: Any) -> Client:
    client = hosted.connect()
    client.Initialize(initialize_request(directory=str(directory), **config))
    client.Start(pb.StartRequest())
    assert (directory / "running").exists()
    return client


def gone(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    # Where nobody waits for orphans, one that has ended stays as a zombie.
    status = Path(f"/proc/{pid}/stat")
    return status.exists() and status.read_text().rpartition(")")[2].split()[0] == "Z"


def test_every_capability(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    client = hosted.connect()

    description = client.Describe(pb.DescribeRequest())
    assert (list(description.interface_versions), description.name, description.version) == (
        [1],
        "full",
        "1.4.0",
    )
    assert list(description.producer.type_urls) == [blitz.LOGS, READING]
    assert list(description.output.type_urls) == [blitz.LOGS]
    pair = description.translator.translations[0]
    assert (pair.from_type_url, pair.to_type_url) == (READING, blitz.LOGS)
    assert description.HasField("effector")
    assert [claim.surface for claim in description.datagen_provider.claims] == [
        "naming.hostname",
        "environment.users",
    ]

    request = pb.ContributeRequest()
    request.config.update({"site": "north"})
    request.grants.add(surface="naming.hostname", mode=pb.CONTRIBUTION_MODE_OVERRIDE)
    request.grants.add(surface="environment.users", mode=pb.CONTRIBUTION_MODE_ADD)
    request.name_subjects.add(surface="naming.hostname", index=4)
    contribution = client.Contribute(request)
    assert list(contribution.names) == ["north-4"]
    assert contribution.environment.users[0].username == "svc-pump"

    client = started(hosted, tmp_path)
    log, reading = client.records(tick(3))
    assert body(log) == blitz.Random.derive(7, 3).choice(["web-01", "web-02", "db-01"])
    assert (reading.payload.type_url, reading.payload.value) == (READING, b"\x00\xff")
    client.Consume(pb.ConsumeRequest(records=[log]))
    assert (tmp_path / "delivered").read_bytes() == log.SerializeToString()
    client.Consume(pb.ConsumeRequest(records=[reading], translation=pair))
    assert [body(item) for item in client.records(pb.GenerateRequest(translation=pair))] == ["00ff"]
    client.OnEnvironmentChange(
        pb.OnEnvironmentChangeRequest(environment_context=environment_context("new-01"))
    )
    assert body(client.records(tick(3))[0]) == "new-01"

    client.Stop(pb.StopRequest())
    assert not (tmp_path / "running").exists()
    end = hosted.stop()
    assert end["exit_code"] == 0
    assert end["seconds"] < 2, "go-plugin did not have to kill it"


def test_output_does_not_break_the_protocol(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    client = started(hosted, tmp_path, mode="print")
    for index in range(3):
        assert len(client.records(tick(index))) == 2
    hosted.stop()
    messages = hosted.messages()
    # The first one was printed before the handshake.
    for message in (
        "before the handshake",
        "from print",
        "caf\u00e9 \\ud800",
        "from the descriptor",
        "from a child",
        "from stderr",
    ):
        assert message in messages
    assert sum(message.count("x") for message in messages if message.strip("x") == "") == 600_000
    assert hosted.messages("warn") == ["from logging"] * 3


def test_a_large_environment(host: Host) -> None:
    client = host(FULL).connect()
    request = initialize_request(directory="/")
    group = blitz.environment_pb2.Group(description="x" * (1 << 20))
    request.environment_context.environment.groups.extend([group] * 60)
    client.Initialize(request)
    request.environment_context.environment.groups.extend([group] * 5)
    with pytest.raises(grpc.RpcError) as caught:
        client.OnEnvironmentChange(
            pb.OnEnvironmentChangeRequest(environment_context=request.environment_context)
        )
    assert caught.value.code() == grpc.StatusCode.RESOURCE_EXHAUSTED


def test_the_socket_is_where_the_host_asks(host: Host, tmp_path: Path) -> None:
    directory = tmp_path / "a %41"
    directory.mkdir()
    hosted = host(FULL, flags=("-socket-dir", str(directory)))
    (socket,) = directory.iterdir()
    assert stat.S_ISSOCK(socket.stat().st_mode)
    assert len(socket.name) <= len("plugin4294967295"), "Blitz leaves this much room"
    hosted.connect().Describe(pb.DescribeRequest())
    hosted.stop()
    assert list(directory.iterdir()) == []


def test_its_own_socket_directory_is_private_and_removed(host: Host) -> None:
    with tempfile.TemporaryDirectory() as temporary:  # Not tmp_path, which is too long for a socket.
        hosted = host(FULL, TMPDIR=temporary)
        (directory,) = Path(temporary).iterdir()
        assert stat.S_IMODE(directory.stat().st_mode) == 0o700
        hosted.stop()
        assert list(Path(temporary).iterdir()) == []


def test_exit_without_stop(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    started(hosted, tmp_path)
    assert hosted.stop()["exit_code"] == 0
    assert not (tmp_path / "running").exists()


def test_exit_when_asked(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    client = started(hosted, tmp_path)
    # go-plugin closes the connection right after this call, which alone would do.
    client.channel.unary_unary("/plugin.GRPCController/Shutdown")(b"", timeout=20)
    eventually(lambda: gone(hosted.pid), "the plugin has ended")
    assert not (tmp_path / "running").exists()


def test_exit_with_a_call_that_hangs(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    client = started(hosted, tmp_path, mode="hang")
    call = client.Generate(tick())
    eventually(lambda: "hanging" in hosted.messages(), "the call hangs")
    client.Describe(pb.DescribeRequest())
    call.cancel()
    end = hosted.stop()
    assert end["exit_code"] == 1
    assert end["seconds"] < 2
    assert not (tmp_path / "running").exists()
    assert "exiting with a call still running" in hosted.messages("warn")


def test_exit_when_the_host_dies(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    started(hosted, tmp_path)
    hosted.process.kill()
    eventually(lambda: gone(hosted.pid), "the plugin has ended")
    assert not (tmp_path / "running").exists()


def test_signals(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL)
    client = started(hosted, tmp_path)
    os.kill(hosted.pid, signal.SIGINT)
    client.records(tick())
    os.kill(hosted.pid, signal.SIGTERM)
    eventually(lambda: gone(hosted.pid), "the plugin has ended")
    assert not (tmp_path / "running").exists()


def test_a_crash_is_not_hidden(host: Host, tmp_path: Path) -> None:
    hosted = host(FULL, flags=("-socket-dir", str(tmp_path)))
    client = started(hosted, tmp_path, mode="crash")
    with pytest.raises(grpc.RpcError) as caught:
        client.records(tick())
    assert caught.value.code() == grpc.StatusCode.UNAVAILABLE
    assert hosted.stop()["exit_code"] == 3


def test_automatic_mtls_is_refused_with_a_reason(host: Host) -> None:
    hosted = host(FULL, flags=("-mtls",), starts=False)
    assert "error" in hosted.ready
    hosted.close()
    assert any("AutoMTLS" in message for message in hosted.messages())


def test_a_wrong_declaration_is_reported(host: Host, tmp_path: Path) -> None:
    plugin = tmp_path / "wrong.py"
    plugin.write_text("import blitz_plugin\nblitz_plugin.serve(blitz_plugin.Plugin())\n")
    hosted = host(plugin, starts=False)
    assert "error" in hosted.ready
    hosted.close()
    assert any("name has to be" in message for message in hosted.messages())


@pytest.mark.parametrize("env", [{}, {"BLITZ_PLUGIN_STDIN": "open"}])
def test_an_empty_standard_input_that_nobody_holds(host: Host, env: dict[str, str]) -> None:
    hosted = host(FULL, **env)
    client = hosted.connect()
    until = time.monotonic() + 1
    while time.monotonic() < until:
        client.Describe(pb.DescribeRequest())
    assert hosted.stop()["exit_code"] == 0


class Held:
    """A plugin that was started as Blitz does it, but without any go-plugin client."""

    def __init__(self) -> None:
        self.process = subprocess.Popen(
            [sys.executable, FULL],
            env={**os.environ, "PLUGIN_PROTOCOL_VERSIONS": "1", "BLITZ_PLUGIN_STDIN": "held"},
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        assert self.process.stdout is not None
        self.address = self.process.stdout.readline().split("|")[3]

    def connect(self) -> Client:
        return Client(grpc.insecure_channel(f"unix:{self.address}"))

    def let_go(self) -> tuple[int, float]:
        """Close every pipe, as the system does for a host that dies. Return how the plugin ended."""
        for pipe in (self.process.stderr, self.process.stdout, self.process.stdin):
            assert pipe is not None
            pipe.close()
        start = time.monotonic()
        return self.process.wait(20), time.monotonic() - start


@pytest.fixture
def held() -> Iterator[Held]:
    held = Held()
    yield held
    held.process.kill()  # In case the test failed.
    held.let_go()


def test_the_host_dies_before_it_connects(held: Held) -> None:
    code, seconds = held.let_go()
    assert code == 0
    assert seconds < 2
    assert not Path(held.address).parent.exists()


def test_held_standard_input_ends(held: Held, tmp_path: Path) -> None:
    client = started(held, tmp_path)
    assert len(client.records(tick())) == 2
    code, seconds = held.let_go()
    assert code == 0
    assert seconds < 2
    assert not (tmp_path / "running").exists()


def test_a_stop_that_hangs_does_not_keep_the_plugin(held: Held, tmp_path: Path) -> None:
    started(held, tmp_path, mode="stuck")
    code, seconds = held.let_go()
    assert code == 1
    assert seconds < 2
    assert not Path(held.address).parent.exists()


def test_blitz_reads_every_kind_of_record(build: Callable[[str], Path]) -> None:
    """Blitz drops a record that it cannot read, so a gap here shows nowhere else.

    Set every field that Blitz needs, and add new kinds.
    """
    resource = {"host.name": "web-01", "telemetry.source": "acme"}
    at: dict[str, Any] = {"time_unix_nano": 5, "resource": resource}
    lasts: dict[str, Any] = {"start_time_unix_nano": 1, "end_time_unix_nano": 2}
    records = [
        blitz.log_record("badge 7", **at),
        blitz.gauge("battery", 0.5, **at),
        blitz.counter("alarms", 3, **at),
        blitz.histogram(
            "latency", bounds=[1, 5], bucket_counts=[1, 2, 1], total=14, minimum=0.5, maximum=7.5, **at
        ),
        blitz.histogram("latency", bounds=[1], bucket_counts=[0, 0], total=0, **at),
        blitz.span("open", trace_id=b"t" * 16, span_id=b"s" * 8, resource=resource, **lasts),
        blitz.flow(src_ip="192.0.2.1", dst_ip="2001:db8::1", packets=10, **at, **lasts),
    ]
    message = pb.GenerateResponse(records=records).SerializeToString()
    decoded = subprocess.run([build("decode")], input=message, capture_output=True, timeout=60)
    assert decoded.returncode == 0, decoded.stderr.decode()
    log, gauge, counter, histogram, empty, span, flow = map(json.loads, decoded.stdout.splitlines())
    assert (log["Message"], gauge["DoubleValue"], counter["IntValue"]) == ("badge 7", 0.5, 3)
    fields = ("HistogramCount", "HistogramSum", "HistogramMin", "HistogramMax")
    assert [histogram[name] for name in fields] == [4, 14, 0.5, 7.5]
    assert empty["HistogramCount"] == 0
    assert (span["Name"], flow["Packets"]) == ("open", 10)


def test_under_the_host_of_blitz(build: Callable[[str], Path], tmp_path: Path) -> None:
    done = subprocess.run(
        [build("blitz"), sys.executable, FULL, tmp_path], capture_output=True, text=True, timeout=60
    )
    assert done.returncode == 0, done.stderr
    result = json.loads(done.stdout)
    # The second tick comes after a crash. What the plugin does must not show it.
    names = [blitz.Random.derive(7, index).choice(["web-01", "web-02", "db-01"]) for index in (0, 1)]
    assert result["ticks"] == [[name, READING] for name in (*names, "new-01")]
    assert result["translated"] == ["00ff"]
    assert result["names"] == ["north-4"]
    assert result["restarts"] == 1
    assert result["seconds_to_stop"] < 2
    assert not (tmp_path / "running").exists()
    log = [json.loads(line) for line in done.stderr.splitlines()]
    assert [entry["level"] for entry in log if entry["msg"] == "from logging"] == ["warn"] * 3


@pytest.mark.parametrize("prelude", ["", "sys.stdout = None"])
def test_a_host_that_never_connects(prelude: str) -> None:
    script = f"""
import runpy, sys
import blitz_plugin._process
blitz_plugin._process._CONNECT_TIMEOUT = 0.1
{prelude}
runpy.run_path(sys.argv[1], run_name="__main__")
"""
    done = subprocess.run(
        [sys.executable, "-c", script, FULL],
        env={**os.environ, "PLUGIN_PROTOCOL_VERSIONS": "1"},
        capture_output=True,
        text=True,
        timeout=20,
        check=True,
    )
    # Nothing but the handshake is on the real standard output.
    assert re.fullmatch(r"1\|1\|unix\|/\S+\|grpc\n", done.stdout), done.stdout


def test_contributions_through_the_real_command(build: Callable[[str], Path], tmp_path: Path) -> None:
    source = (Path(__file__).parent / "plugins" / "contributor.py").read_text()
    program = tmp_path / "plugins" / "contributor"
    program.parent.mkdir()
    program.write_text(f"#!{sys.executable}\n{source}")
    program.chmod(0o755)
    # The user has a UPN, which needs a domain.
    config = (
        "output: {type: stdout}\nenvironment: {domain_name: example.com}\n"
        "plugins:\n  - name: contributor\n    seed: 7\n    rate: 10ms\n"
    )
    (tmp_path / "config.yaml").write_text(config)
    refused = run_blitz(build, tmp_path)
    assert refused.returncode != 0
    assert "    datagen: [naming.hostname]" in refused.stderr, "replacing needs the user"

    (tmp_path / "config.yaml").write_text(config + "    datagen: [naming.hostname]\n")
    done = run_blitz(build, tmp_path)
    assert done.returncode == 0, done.stdout + done.stderr
    line, _ = re.findall(r"^contributed .*$", done.stdout, re.MULTILINE)
    users = re.findall(r" user=(\S+)", line)
    assert users[-1] == "svc-pump" and len(users) > 1, "the built-in users stay"
    hosts = re.findall(r" host=(\S+)", line)
    assert hosts == [f"m{n}-{blitz.Random.derive(7, n).below(1000)}" for n in range(len(hosts))]
    assert hosts


def test_two_instances_of_the_real_command(build: Callable[[str], Path], tmp_path: Path) -> None:
    """The plugin answers its first change with an error that it does not handle, and gets it again."""
    source = (Path(__file__).parent / "plugins" / "follower.py").read_text()
    program = tmp_path / "follower"
    program.write_text(f"#!{sys.executable}\n{source}")
    program.chmod(0o755)
    token = "follow-me"

    def start(instance: str, servers: str) -> tuple[subprocess.Popen[bytes], Path]:
        directory = tmp_path / instance
        directory.mkdir()
        (directory / "config.yaml").write_text(f"""
output: {{type: stdout}}
coordination:
  simulation: sim
  instance: {instance}
  environmentProvider: a
  heartbeatInterval: 100ms
  memberTimeout: 2s
plugins:
  - name: follower
    path: {program}
    rate: 10ms
""")
        command = [
            str(build("../../../../cmd/blitz")),
            "--config",
            "config.yaml",
            "--metrics-port",
            str(free_port()),
        ]
        env = {**os.environ, "BLITZ_COORDINATION_SERVERS": servers, "BLITZ_COORDINATION_TOKEN": token}
        output = directory / "output"
        with output.open("wb") as file:
            return subprocess.Popen(command, cwd=directory, stdout=file, stderr=file, env=env), output

    def logs(output: Path, line: str) -> None:
        eventually(lambda: f"{line}\n" in output.read_text(), f"{output.parent.name} logs {line!r}")

    running: list[subprocess.Popen[bytes]] = []
    nats = subprocess.Popen([build("nats"), token], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    try:
        assert nats.stdin is not None and nats.stdout is not None
        servers = nats.stdout.readline().decode().strip()
        first, output = start("a", servers)
        running.append(first)
        logs(output, "instance=a peers= changes=")
        second, other = start("b", servers)
        running.append(second)
        logs(other, "instance=b peers=a changes=")
        logs(output, "instance=a peers= changes=2")
        logs(output, "instance=a peers=b changes=2,2")
        second.kill()
        logs(output, "instance=a peers= changes=2,2,3")
    finally:
        for process in running:
            process.kill()
            process.wait()
        nats.communicate()
