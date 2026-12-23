local plugin = {
  name = "door-badges",
  version = "1.0.0",
  produces = {blitz.LOGS},
}

function plugin:initialize()
  for setting in pairs(self.config) do
    if setting ~= "doors" then
      error(blitz.ConfigError("there is no setting " .. setting))
    end
  end
  self.doors = self.config.doors
  if self.doors == nil then
    self.doors = {"lobby"}
  end
  local wrong = blitz.ConfigError("doors has to be a list with at least one name")
  if type(self.doors) ~= "table" or #self.doors == 0 then
    error(wrong)
  end
  for _, door in ipairs(self.doors) do
    if type(door) ~= "string" or door == "" then
      error(wrong)
    end
  end
end

function plugin:produce(tick)
  local user = tick.random:choice(self.environment.users)
  local door = tick.random:choice(self.doors)
  local time = blitz.format_time(tick.time_unix_nano, "%Y-%m-%dT%H:%M:%SZ")
  return blitz.log_record{
    body = string.format("%s badge accepted user=%s door=%s", time, user.username, door),
    time_unix_nano = tick.time_unix_nano,
    severity_text = "INFO",
    resource = {["host.name"] = "badge-" .. door, ["telemetry.source"] = self.name},
  }
end

return plugin
