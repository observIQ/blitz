"""A plugin with every capability, for the end-to-end tests."""

import logging
import os
import subprocess
import sys
import threading
from collections.abc import Iterable
from pathlib import Path

import blitz_plugin as blitz

READING = "type.googleapis.com/acme.test.v1.Reading"  # A type that nobody has the code of.


class Full(blitz.Plugin):
    name = "full"
    version = "1.4.0"
    produces = (blitz.LOGS, READING)
    delivers = (blitz.LOGS,)
    translates = ((READING, blitz.LOGS),)
    contributes = (blitz.Claim.override("naming.hostname"), blitz.Claim.add("environment.users"))

    def initialize(self) -> None:
        self.directory = Path(self.config["directory"])

    def produce(self, tick: blitz.Tick) -> Iterable[blitz.Record]:
        match self.config.get("mode"):
            case "print":
                self.print_everywhere()
            case "hang":
                logging.warning("hanging")
                threading.Event().wait()
            case "crash":
                os._exit(3)
        yield self.log(tick.random.choice(self.environment.systems).hostname, tick.time_unix_nano)
        opaque = blitz.Record()
        opaque.payload.type_url = READING
        opaque.payload.value = b"\x00\xff"
        yield opaque

    def print_everywhere(self) -> None:
        print("from print")
        print("caf\u00e9 \ud800")
        sys.stdout.write("x" * 200_000 + "\n")
        os.write(1, b"from the descriptor\n")
        subprocess.run([sys.executable, "-c", "print('from a child')"], check=True)
        print("from stderr", file=sys.stderr)
        logging.getLogger("acme").warning("from logging")

    def log(self, body: str, at: int) -> blitz.Record:
        return blitz.log_record(
            body, time_unix_nano=at, resource={"host.name": "a", "telemetry.source": self.name}
        )

    def deliver(self, batch: blitz.Batch) -> None:
        with (self.directory / "delivered").open("ab") as file:
            for record in batch:
                file.write(record.SerializeToString())

    def translate(self, batch: blitz.Batch) -> Iterable[blitz.Record]:
        return [self.log(record.payload.value.hex(), 1) for record in batch]

    def start(self) -> None:
        (self.directory / "running").touch()

    def stop(self) -> None:
        print("stopping" * 1000)  # Has to work even if nobody reads it anymore.
        if self.config.get("mode") == "stuck":
            threading.Event().wait()
        (self.directory / "running").unlink()

    def contribute(self, request: blitz.ContributeRequest) -> blitz.ContributeResponse:
        users = blitz.environment_pb2.Environment()
        users.users.add(username="svc-pump")
        return blitz.contribution(
            names=[f"{request.config['site']}-{subject.index}" for subject in request.name_subjects],
            environment=users if "environment.users" in request.grants else None,
        )


if __name__ == "__main__":
    print("before the handshake")
    blitz.serve(Full())
