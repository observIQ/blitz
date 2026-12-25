% BLITZ(1)
% Bindplane Team
%

# NAME

blitz - telemetry generation and simulation tool.

# SYNOPSIS

blitz [--config <file>] [flags...]

blitz control status|set|restart|reload [--config <file>] [flags...]

blitz capacity --max-data <size> [--config <file>] [flags...]

# DESCRIPTION

Blitz generates telemetry traffic using configurable generators and outputs.
Configuration can be supplied via a YAML file, flags, or environment variables.

**blitz control** reads and changes the load of a running blitz that has
**control.enabled** set. See *Controlling a Running Blitz* below.

**blitz capacity** measures how much a Splunk HEC endpoint takes. See *Measuring a
Splunk HEC Endpoint* below.

# EXIT STATUS

**0**
:   Success.

**1**
:   An error. For **blitz control**, a mistake in the command or its configuration.
    For **blitz capacity**, also a measurement without a result.

**2**
:   **blitz control**: no blitz answers.

**3**
:   **blitz control**: blitz refuses, and nothing has changed.

# SIGNALS

**SIGINT**, **SIGTERM**
:   Shut down in order.

**SIGUSR1**
:   Start the generation count over.

**SIGUSR2**
:   Take over the load settings of the configuration file.