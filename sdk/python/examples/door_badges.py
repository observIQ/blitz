import blitz_plugin as blitz


class DoorBadges(blitz.Plugin):
    name = "door-badges"
    version = "1.0.0"
    produces = (blitz.LOGS,)

    def initialize(self):
        if unknown := sorted(self.config.keys() - {"doors"}):
            raise blitz.ConfigError(f"there is no setting {unknown[0]}")
        doors = self.config.get("doors")
        self.doors = ["lobby"] if doors is None else doors
        names = self.doors if isinstance(self.doors, list) else []
        if not names or not all(isinstance(name, str) and name for name in names):
            raise blitz.ConfigError("doors has to be a list with at least one name")

    def produce(self, tick):
        user = tick.random.choice(self.environment.users)
        door = tick.random.choice(self.doors)
        yield blitz.log_record(
            f"{tick.time:%Y-%m-%dT%H:%M:%SZ} badge accepted user={user.username} door={door}",
            time_unix_nano=tick.time_unix_nano,
            severity_text="INFO",
            resource={"host.name": f"badge-{door}", "telemetry.source": self.name},
        )


if __name__ == "__main__":
    blitz.serve(DoorBadges())
