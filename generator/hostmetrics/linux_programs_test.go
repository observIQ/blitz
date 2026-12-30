package hostmetrics

import (
	"strings"
	"testing"

	"github.com/observiq/blitz/internal/datagen"
	"github.com/stretchr/testify/require"
)

// The processes of a Linux machine come from the programs that its services and
// applications name: one table has the paths, accounts and units for both.
func TestProcessesFitTheServicesAndApplications(t *testing.T) {
	const (
		apacheOn   = "/usr/sbin/apache2 -k start"
		httpd      = "/usr/sbin/httpd -DFOREGROUND"
		dockerd    = "/usr/bin/dockerd -H fd:// --containerd=/run/containerd/containerd.sock"
		redHatDB   = "/usr/bin/postgres -D /var/lib/pgsql/data"
		postmaster = "/usr/bin/postmaster -D /var/lib/pgsql/data"
		mysqld     = "/usr/libexec/mysqld --basedir=/usr"
		java       = "/bin/java -jar /var/myapp/myapp.jar"
		redHat17   = "/usr/lib/jvm/java-17-temurin-jdk" + java
		debian17   = "/usr/lib/jvm/temurin-17-jdk-arm64" + java
	)
	debianDB := func(major string) string {
		return "/usr/lib/postgresql/" + major + "/bin/postgres -D /var/lib/postgresql/" + major + "/main -c config_file=/etc/postgresql/" + major + "/main/postgresql.conf"
	}
	for _, tc := range []struct {
		name, version string
		// The executable is another one than the command where that is a link.
		redis, web, webWorker  string
		commands               []string
		syslogOwner, nginxUser string
	}{
		{"Ubuntu", "26.04.1", "/usr/bin/redis-check-rdb", apacheOn + " -DFOREGROUND", "www-data", []string{debianDB("18"), "/usr/sbin/mysqld", dockerd, debian17}, "syslog", "www-data"},
		{"Ubuntu", "24.04.3", "/usr/bin/redis-check-rdb", apacheOn, "www-data", []string{debianDB("16"), "/usr/sbin/mysqld", dockerd, debian17}, "syslog", "www-data"},
		{"Debian GNU/Linux", "13", "/usr/bin/redis-check-rdb", apacheOn, "www-data", []string{debianDB("17"), "/usr/sbin/mysqld", strings.Replace(dockerd, "/bin/", "/sbin/", 1), debian17}, "root", "www-data"},
		{"Red Hat Enterprise Linux", "9.6", "/usr/bin/redis-server", httpd, "apache", []string{postmaster, mysqld, dockerd, redHat17}, "root", "nginx"},
		{"Red Hat Enterprise Linux", "10.3", "/usr/bin/redis-server", httpd, "apache", []string{redHatDB, mysqld, dockerd, redHat17}, "root", "nginx"},
		{"Rocky Linux", "10.3", "/usr/bin/redis-server", httpd, "apache", []string{redHatDB, mysqld, dockerd, redHat17}, "root", "nginx"},
		{"AlmaLinux", "10.3", "/usr/bin/redis-server", httpd, "apache", []string{redHatDB, mysqld, dockerd, redHat17}, "root", "nginx"},
		{"CentOS Linux", "8", "/usr/bin/redis-server", httpd, "apache", []string{postmaster, mysqld, dockerd, "/usr/lib/jvm/temurin-17-jdk" + java}, "root", "nginx"},
		{"Fedora Linux", "45", "/usr/bin/redis-server", httpd, "apache", []string{
			redHatDB, mysqld, redHat17,
			dockerd + " --selinux-enabled --userland-proxy-path /usr/bin/docker-proxy --init-path /usr/bin/tini-static",
		}, "root", "nginx"},
	} {
		t.Run(tc.name+" "+tc.version, func(t *testing.T) {
			o := datagen.OSInfo{Type: datagen.OSLinux, Name: tc.name, Version: tc.version}
			s := &datagen.SystemIdentity{Hostname: "h", OSInfo: o, Arch: datagen.ArchARM64, Role: datagen.RoleServer}
			services := []string{
				datagen.ProgramSSH, datagen.ProgramCron, datagen.ProgramSyslog, datagen.ProgramJournal, datagen.ProgramNodeExporter,
				datagen.ProgramNetworkManager, datagen.ProgramTime, datagen.ProgramLibvirt, datagen.ProgramNova, datagen.ProgramNeutron,
				datagen.AppNginx, datagen.AppDocker, datagen.AppPostgreSQL,
			}
			for _, name := range services {
				p, ok := datagen.ProgramOf(o, s.Arch, name)
				require.True(t, ok, name)
				start := datagen.StartAutomatic
				if p.OnDemand {
					start = datagen.StartManual
				}
				s.Services = append(s.Services, &datagen.ServiceIdentity{Name: p.Unit, BinaryPath: p.Path, Account: p.Account, StartType: start})
			}
			for _, name := range []string{datagen.AppApacheHTTPServer, datagen.AppMySQL, datagen.AppRedis, datagen.AppOpenJDK, datagen.AppNodeJS} {
				s.Applications = append(s.Applications, &datagen.ApplicationIdentity{Name: name})
			}
			ps := newRig(t, environmentOf(s), s).processes()

			for _, v := range s.Services {
				command, unit := v.BinaryPath, v.Name+".service"
				switch v.Name {
				case "nginx":
					command = "nginx: master process " + v.BinaryPath
				case "postgresql":
					if o.DebianFamily() {
						continue // among the commands
					}
				case "sshd", "ssh":
					command = "sshd: " + v.BinaryPath
					if v.StartType == datagen.StartManual {
						require.Empty(t, named(ps, "sshd"))
						continue
					}
				}
				executable, found := v.BinaryPath[strings.LastIndex(v.BinaryPath, "/")+1:], false
				if v.Name == "neutron-openvswitch-agent" {
					executable = kernelName(executable) // the name of a script
				}
				group := "0::/system.slice/" + unit
				if tc.name == "CentOS Linux" {
					group = "" // it has the old control groups
				}
				for _, p := range ps {
					owner := p.text("process.owner")
					if p.text("process.cgroup") != group || p.text("process.executable.name") != executable {
						continue
					}
					if line := p.text("process.command_line"); line != "" {
						require.True(t, strings.HasPrefix(line, command) || strings.HasPrefix(line, "nginx: worker") || strings.HasPrefix(line, "postgres: "), line)
					}
					found = found || owner == v.Account
				}
				require.True(t, found, "no process of %s runs as %s", unit, v.Account)
			}
			for _, command := range append(tc.commands, tc.web, "/usr/bin/node /var/myapp/server.js") {
				count := 0
				for _, p := range ps {
					if p.text("process.command_line") == command {
						count++
					}
				}
				require.Positive(t, count, command)
			}
			require.Equal(t, tc.redis, only(t, ps, "/usr/bin/redis-server 127.0.0.1:6379").text("process.executable.path"))
			for name, owner := range map[string]string{"rsyslogd": tc.syslogOwner, tc.web[len("/usr/sbin/"):strings.Index(tc.web, " ")]: tc.webWorker, "nginx": tc.nginxUser} {
				all := named(ps, name)
				require.NotEmpty(t, all, name)
				require.Equal(t, owner, all[len(all)-1].text("process.owner"), name)
			}
		})
	}
}

// The server names its processes, and what they are called depends on its version.
func TestPostgreSQLProcessesFitTheVersion(t *testing.T) {
	for _, tc := range []struct {
		name, version, executable, path string
		want                            []string
	}{
		{"Rocky Linux", "8.10", "postmaster", "/usr/bin/postgres", []string{
			"logger process   ", "checkpointer process   ", "writer process   ", "wal writer process   ", "autovacuum launcher process   ",
			"bgworker: logical replication launcher   ", "stats collector process   ", "postgres postgres [local] idle",
		}},
		{"Ubuntu", "20.04.6", "postgres", "/usr/lib/postgresql/12/bin/postgres", []string{
			"12/main: checkpointer   ", "12/main: background writer   ", "12/main: walwriter   ", "12/main: autovacuum launcher   ",
			"12/main: logical replication launcher   ", "12/main: stats collector   ", "12/main: postgres postgres [local] idle",
		}},
		{"Ubuntu", "22.04.5", "postgres", "/usr/lib/postgresql/14/bin/postgres", []string{
			"14/main: checkpointer", "14/main: background writer", "14/main: walwriter", "14/main: autovacuum launcher",
			"14/main: logical replication launcher", "14/main: stats collector", "14/main: postgres postgres [local] idle",
		}},
		{"Debian GNU/Linux", "13", "postgres", "/usr/lib/postgresql/17/bin/postgres", []string{
			"17/main: checkpointer", "17/main: background writer", "17/main: walwriter", "17/main: autovacuum launcher",
			"17/main: logical replication launcher", "17/main: postgres postgres [local] idle",
		}},
		{"Fedora Linux", "45", "postgres", "/usr/bin/postgres", []string{
			"logger", "checkpointer", "background writer", "walwriter", "autovacuum launcher", "logical replication launcher",
			"io worker 0", "io worker 1", "io worker 2", "postgres postgres [local] idle",
		}},
	} {
		t.Run(tc.name+" "+tc.version, func(t *testing.T) {
			s := &datagen.SystemIdentity{
				Hostname: "h", OSInfo: datagen.OSInfo{Type: datagen.OSLinux, Name: tc.name, Version: tc.version}, Arch: datagen.ArchAMD64, Role: datagen.RoleServer,
				Applications: []*datagen.ApplicationIdentity{{Name: datagen.AppPostgreSQL}},
			}
			var got []string
			for _, p := range newRig(t, environmentOf(s), s).processes() {
				if p.text("process.executable.path") != tc.path {
					continue
				}
				require.Equal(t, tc.executable, p.text("process.executable.name"))
				if title, ok := strings.CutPrefix(p.text("process.command_line"), "postgres: "); ok {
					got = append(got, title)
				}
			}
			require.ElementsMatch(t, tc.want, got)
		})
	}
}
