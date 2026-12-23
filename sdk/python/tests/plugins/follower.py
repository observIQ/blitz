"""Logs which other instances run, and the revision of each change. It fails the first one."""

from collections.abc import Iterable

import blitz_plugin as blitz


class Follower(blitz.Plugin):
    name = "follower"
    produces = (blitz.LOGS,)

    def initialize(self) -> None:
        self.peers = self.snapshot.peers
        self.changes: list[str] = []

    def environment_changed(self) -> None:
        self.changes.append(str(self.snapshot.revision))
        if len(self.changes) == 1:
            raise ValueError("not this time")
        self.peers = self.snapshot.peers

    def produce(self, tick: blitz.Tick) -> Iterable[blitz.Record]:
        peers, changes = ",".join(self.peers), ",".join(self.changes)
        yield blitz.log_record(
            f"instance={self.snapshot.instance} peers={peers} changes={changes}",
            time_unix_nano=tick.time_unix_nano,
            resource={"host.name": self.name, "telemetry.source": self.name},
        )


if __name__ == "__main__":
    blitz.serve(Follower())
