-- A plugin for tests. It logs which other instances run, and the revision of each change
-- that it was told about. It fails the first one.
local plugin = {name = "follower", produces = {blitz.LOGS}}
local peers, changes = "", {}

function plugin:initialize()
  peers = table.concat(self.snapshot.peers, ",")
end

function plugin:environment_changed()
  table.insert(changes, self.snapshot.revision)
  if #changes == 1 then
    error("not this time")
  end
  peers = table.concat(self.snapshot.peers, ",")
end

function plugin:produce(tick)
  return blitz.log_record{
    body = "instance=" .. self.snapshot.instance .. " peers=" .. peers .. " changes=" .. table.concat(changes, ","),
    time_unix_nano = tick.time_unix_nano,
    resource = {["host.name"] = self.name, ["telemetry.source"] = self.name},
  }
end

return plugin
