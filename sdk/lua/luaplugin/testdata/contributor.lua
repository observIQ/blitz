-- A plugin for tests. It adds a user to the simulated environment, replaces every
-- hostname, and then logs what Blitz made of that.
local plugin = {
  name = "contributor",
  produces = {blitz.LOGS},
  contributes = {blitz.Claim.add("environment.users"), blitz.Claim.override("naming.hostname")},
}

function plugin:contribute(request)
  local answer = {names = {}}
  if request.grants["environment.users"] then
    answer.environment = {users = {{
      username = "svc-pump", display_name = "Pump Service", upn = "svc-pump@example.com",
      sid = "S-1-5-21-1-2-3-9001", dn = "CN=Pump Service,DC=example,DC=com",
    }}}
  end
  for i, subject in ipairs(request.name_subjects) do
    answer.names[i] = string.format("m%d-%d", subject.index, request:random(subject.index):below(1000))
  end
  return blitz.contribution(answer)
end

function plugin:produce(tick)
  local found = {}
  for _, system in ipairs(self.environment.systems) do
    table.insert(found, "host=" .. system.hostname)
  end
  for _, user in ipairs(self.environment.users) do
    table.insert(found, "user=" .. user.username)
  end
  return blitz.log_record{
    body = "contributed " .. table.concat(found, " "), time_unix_nano = tick.time_unix_nano,
    resource = {["host.name"] = self.name, ["telemetry.source"] = self.name},
  }
end

return plugin
