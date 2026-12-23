describe package('blitz') do
    it { should_not be_installed }
end

%w[blitz blitz-lua].each do |program|
describe file("/usr/bin/#{program}") do
    it { should_not exist }
end
end

# Uninstall should not remove user.
describe user('blitz') do
    it { should exist }
end

# Uninstall should ot remove group.
describe group('blitz') do
    it { should exist }
end

describe systemd_service('blitz') do
    it { should_not be_installed }
    it { should_not be_enabled }
    it { should_not be_running }
end

describe processes('blitz') do
    it { should_not exist }
end