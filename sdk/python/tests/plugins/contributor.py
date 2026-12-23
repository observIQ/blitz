"""Adds a user to the simulated environment, replaces every hostname, and logs the result."""

from collections.abc import Iterable

import blitz_plugin as blitz


class Contributor(blitz.Plugin):
    name = "contributor"
    produces = (blitz.LOGS,)
    contributes = (blitz.Claim.add("environment.users"), blitz.Claim.override("naming.hostname"))

    def contribute(self, request: blitz.ContributeRequest) -> blitz.ContributeResponse:
        environment = None
        if "environment.users" in request.grants:
            environment = blitz.environment_pb2.Environment()
            environment.users.add(
                username="svc-pump",
                display_name="Pump Service",
                upn="svc-pump@example.com",
                sid="S-1-5-21-1-2-3-9001",
                dn="CN=Pump Service,DC=example,DC=com",
            )
        indexes = [subject.index for subject in request.name_subjects]
        return blitz.contribution(
            environment=environment, names=[f"m{n}-{request.random(n).below(1000)}" for n in indexes]
        )

    def produce(self, tick: blitz.Tick) -> Iterable[blitz.Record]:
        found = [f"host={system.hostname}" for system in self.environment.systems]
        found += [f"user={user.username}" for user in self.environment.users]
        yield blitz.log_record(
            "contributed " + " ".join(found),
            time_unix_nano=tick.time_unix_nano,
            resource={"host.name": self.name, "telemetry.source": self.name},
        )


if __name__ == "__main__":
    blitz.serve(Contributor())
