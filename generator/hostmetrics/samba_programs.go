package hostmetrics

import (
	"cmp"
	"strings"

	"github.com/observiq/blitz/internal/datagen"
)

// sambaController is what a Samba domain controller of one version runs, as a real one
// without clients showed it. Unlike elsewhere in the program tables, the sizes and costs
// are measurements. Where only the sum of the processor time is known, half of it counts
// as user time.
type sambaController struct {
	// plain marks a build whose tasks keep the command line of the samba program. In the
	// others, the command line says what the task is.
	plain bool
	// partial marks a recording without the descriptors and the disk traffic. The
	// metrics of those are missing too.
	partial bool
	// waiterMiB is the resident memory of a process that waits for another.
	waiterMiB float64
	// processes are in the order of their start.
	processes []sambaProcess
}

type sambaProcess struct {
	// name is a task of the samba program, "ldap[master]" or "ldap(0)", or a key of
	// sambaPrograms.
	name string
	// parent is the position in the table, from 1, of the process that started it.
	parent                  int
	residentMiB, virtualMiB float64
	files                   int
	idle                    work
}

const sambaPath = "/usr/sbin/samba"

var (
	sambaArgs       = []string{"-D", "--option=server role check:inhibit=yes", "--foreground"}
	smbdProcess     = processSpec{path: "/usr/sbin/smbd", args: sambaArgs}
	winbinddProcess = processSpec{path: "/usr/sbin/winbindd", args: sambaArgs}
)

// sambaPrograms are the processes that are no task of the samba program. A %s stands for
// the short name of the domain. {arch} is that of debianLibraries, since only Ubuntu has
// such a program.
var sambaPrograms = map[string]processSpec{
	"samba":         {title: "samba: root process"},
	"krb5kdc":       {path: "/usr/sbin/krb5kdc", args: []string{"-n"}},
	"smbd":          smbdProcess,
	"smbd-notifyd":  smbdProcess,
	"smbd-cleanupd": smbdProcess,
	"cleanupd":      smbdProcess,
	"lpqd":          smbdProcess,
	"samba-bgqd": {
		path: "/usr/lib/{arch}/samba/samba-bgqd",
		args: []string{"--ready-signal-fd=46", "--parent-watch-fd=12", "--debuglevel=0", "-F"},
	},
	"winbindd":        winbinddProcess,
	"winbindd domain": {path: winbinddProcess.path, title: "winbindd: domain child [%s]"},
	"winbindd idmap":  {path: winbinddProcess.path, title: "winbindd: idmap child"},
	"wb[%s]":          winbinddProcess,
	"wb-idmap":        winbinddProcess,
}

// debianLibraries are the names that Debian and Ubuntu give the directory for the
// libraries of an architecture, from https://wiki.debian.org/Multiarch/Tuples.
var debianLibraries = map[datagen.Arch]string{
	datagen.ArchAMD64: "x86_64-linux-gnu",
	datagen.ArchARM32: "arm-linux-gnueabihf",
	datagen.ArchARM64: "aarch64-linux-gnu",
	datagen.ArchIA64:  "ia64-linux-gnu",
	datagen.ArchPPC32: "powerpc-linux-gnu",
	datagen.ArchPPC64: "powerpc64le-linux-gnu",
	datagen.ArchS390X: "s390x-linux-gnu",
	datagen.ArchX86:   "i386-linux-gnu",
}

// kernelName is the part of a process's name that the kernel keeps.
func kernelName(name string) string { return name[:min(len(name), 15)] }

// samba returns the processes of a domain controller. Between a task and each process that
// it starts, there is one that waits for the other's end.
func samba(h *host, _ load) []processSpec {
	rel, _ := datagen.SambaReleaseOf(h.id.OSInfo)
	controller := sambaControllers[rel.Version]
	inDomain := strings.NewReplacer("%s", cmp.Or(h.netBIOS, "WORKGROUP")).Replace
	var out []processSpec
	add := func(p processSpec) int {
		if p.path == "" {
			p.path = sambaPath
			if controller.plain {
				p.title, p.args = "", []string{"--foreground", "--no-process-group"}
			}
		}
		p.owner, p.unit, p.threads, p.partial = "root", rel.Unit+".service", 1, controller.partial
		out = append(out, p)
		return len(out)
	}
	at := make([]int, len(controller.processes)+1) // where in out the processes of the table are
	for i, row := range controller.processes {
		p := sambaPrograms[row.name]
		// An architecture that is not in the list gets the path of amd64.
		p.path = strings.Replace(p.path, "{arch}", cmp.Or(debianLibraries[h.id.Arch], debianLibraries[datagen.ArchAMD64]), 1)
		if task, ok := strings.CutSuffix(row.name, "[master]"); ok {
			p.title = "samba: task[" + task + "] pre-fork master"
		} else if task, worker, ok := strings.Cut(row.name, "("); ok {
			p.title = "samba: task[" + task + "] pre-forked worker(" + worker
		}
		name, _, _ := strings.Cut(row.name, " ")
		p.name, p.title, p.parent = kernelName(inDomain(name)), inDomain(p.title), at[row.parent]
		p.residentMiB, p.virtualMiB, p.files, p.idle = row.residentMiB, row.virtualMiB, row.files, row.idle
		if p.parent > 0 && out[p.parent-1].path == sambaPath {
			p.parent = add(processSpec{
				title: "samba: tfork waiter process(%d)", waits: true, parent: p.parent,
				residentMiB: controller.waiterMiB, virtualMiB: controller.processes[0].virtualMiB, files: 2,
			})
		}
		at[i+1] = add(p)
	}
	return out
}

// sambaControllers has an entry for each version of Samba that datagen knows.
var sambaControllers = map[string]sambaController{
	"4.13.13": {waiterMiB: 25.6, processes: []sambaProcess{ // Debian 11
		{"samba", 0, 42.0, 129.0, 48, work{user: 6e-07, system: 6e-07}},
		{"s3fs[master]", 1, 26.5, 129.0, 24, work{user: 4e-07, system: 4e-07}},
		{"rpc[master]", 1, 28.7, 129.0, 37, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 58.3, 135.7, 50, work{user: 1e-06, system: 1e-06, write: 5}},
		{"nbt[master]", 1, 32.6, 129.0, 31, work{user: 0, system: 0}},
		{"rpc(0)", 3, 40.1, 129.6, 48, work{user: 0.0001, system: 7e-05, write: 12124}},
		{"wrepl[master]", 1, 26.4, 129.0, 27, work{user: 8e-07, system: 8e-07}},
		{"ldap[master]", 1, 35.1, 129.0, 50, work{user: 6e-07, system: 6e-07}},
		{"rpc(1)", 3, 26.3, 93.7, 18, work{user: 3e-07, system: 3e-07}},
		{"cldap[master]", 1, 33.0, 129.0, 35, work{user: 2e-06, system: 2e-06}},
		{"rpc(2)", 3, 26.3, 93.7, 19, work{user: 3e-07, system: 3e-07}},
		{"rpc(3)", 3, 26.3, 93.7, 20, work{user: 4e-07, system: 4e-07}},
		{"kdc[master]", 1, 26.7, 129.0, 56, work{user: 4e-07, system: 4e-07}},
		{"drepl[master]", 1, 33.3, 129.0, 35, work{user: 0.0001, system: 2e-05}},
		{"winbindd[master]", 1, 26.5, 129.0, 40, work{user: 6e-07, system: 6e-07}},
		{"kdc(0)", 13, 33.4, 127.8, 38, work{user: 7e-07, system: 7e-07}},
		{"ntp_signd[master]", 1, 31.8, 129.0, 40, work{user: 3e-07, system: 3e-07}},
		{"kdc(1)", 13, 33.4, 127.8, 39, work{user: 6e-07, system: 6e-07}},
		{"winbindd", 15, 53.4, 129.4, 31, work{user: 4e-06, system: 4e-06, write: 5}},
		{"kcc[master]", 1, 39.8, 129.0, 41, work{user: 0, system: 1e-05}},
		{"dnsupdate[master]", 1, 31.8, 129.0, 43, work{user: 5e-06, system: 5e-06, write: 18}},
		{"kdc(2)", 13, 33.4, 127.8, 40, work{user: 6e-07, system: 6e-07}},
		{"dns[master]", 1, 33.3, 129.5, 50, work{user: 6e-07, system: 6e-07}},
		{"kdc(3)", 13, 33.4, 127.8, 41, work{user: 3e-07, system: 3e-07}},
		{"smbd-notifyd", 4, 37.5, 134.2, 31, work{user: 4e-07, system: 4e-07}},
		{"cleanupd", 4, 34.6, 134.2, 30, work{user: 3e-07, system: 3e-07}},
		{"winbindd domain", 19, 41.3, 130.0, 34, work{user: 4e-07, system: 4e-07}},
		{"lpqd", 4, 37.7, 135.7, 45, work{user: 1e-06, system: 1e-06, write: 5}},
		{"ldap(0)", 8, 31.8, 127.8, 34, work{user: 5e-07, system: 5e-07}},
		{"ldap(1)", 8, 31.8, 127.8, 35, work{user: 5e-07, system: 5e-07}},
		{"ldap(2)", 8, 31.8, 127.8, 36, work{user: 4e-07, system: 4e-07}},
		{"ldap(3)", 8, 31.8, 127.8, 37, work{user: 8e-07, system: 8e-07}},
	}},
	"4.15.13": {waiterMiB: 30.3, processes: []sambaProcess{ // Ubuntu 22.04
		{"samba", 0, 46.1, 134.3, 48, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 31.9, 134.3, 24, work{user: 5e-07, system: 5e-07}},
		{"rpc[master]", 1, 33.5, 134.3, 37, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 62.9, 142.8, 49, work{user: 2e-06, system: 0, write: 5}},
		{"nbt[master]", 1, 38.8, 134.3, 31, work{user: 0, system: 0}},
		{"wrepl[master]", 1, 31.8, 134.3, 27, work{user: 7e-07, system: 7e-07}},
		{"rpc(0)", 3, 37.9, 99.4, 36, work{user: 0.0002, system: 8e-05, write: 11902}},
		{"ldap[master]", 1, 41.2, 134.3, 50, work{user: 1e-06, system: 0}},
		{"rpc(1)", 3, 31.7, 99.0, 18, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 39.4, 134.3, 35, work{user: 1e-06, system: 1e-06}},
		{"kdc[master]", 1, 32.2, 134.3, 56, work{user: 7e-07, system: 7e-07}},
		{"rpc(2)", 3, 31.7, 99.0, 19, work{user: 8e-07, system: 8e-07}},
		{"drepl[master]", 1, 40.1, 134.3, 35, work{user: 8e-05, system: 3e-05}},
		{"rpc(3)", 3, 31.7, 99.0, 20, work{user: 3e-07, system: 3e-07}},
		{"kdc(0)", 11, 39.6, 133.1, 38, work{user: 5e-07, system: 5e-07}},
		{"winbindd[master]", 1, 31.9, 134.3, 40, work{user: 4e-07, system: 4e-07}},
		{"kdc(1)", 11, 39.6, 133.1, 39, work{user: 3e-07, system: 3e-07}},
		{"ntp_signd[master]", 1, 38.2, 134.3, 40, work{user: 6e-07, system: 6e-07}},
		{"winbindd", 16, 57.9, 135.4, 33, work{user: 6e-06, system: 6e-06, write: 5}},
		{"kcc[master]", 1, 44.8, 134.3, 41, work{user: 0, system: 8e-06}},
		{"kdc(2)", 11, 39.6, 133.1, 40, work{user: 7e-07, system: 7e-07}},
		{"dnsupdate[master]", 1, 38.2, 134.3, 43, work{user: 0, system: 9e-06, write: 14}},
		{"kdc(3)", 11, 39.6, 133.1, 41, work{user: 4e-07, system: 4e-07}},
		{"dns[master]", 1, 39.9, 134.7, 50, work{user: 6e-07, system: 6e-07}},
		{"smbd-notifyd", 4, 43.6, 141.4, 31, work{user: 3e-07, system: 3e-07}},
		{"cleanupd", 4, 40.8, 141.4, 30, work{user: 3e-07, system: 3e-07}},
		{"winbindd domain", 19, 44.3, 135.4, 32, work{user: 4e-07, system: 4e-07}},
		{"winbindd idmap", 19, 44.9, 135.4, 32, work{user: 7e-07, system: 7e-07}},
		{"samba-bgqd", 4, 59.5, 142.1, 25, work{user: 1e-06, system: 1e-06, write: 5}},
		{"ldap(0)", 8, 38.4, 133.1, 34, work{user: 5e-07, system: 5e-07}},
		{"ldap(1)", 8, 38.4, 133.1, 35, work{user: 9e-07, system: 9e-07}},
		{"ldap(2)", 8, 38.4, 133.1, 36, work{user: 7e-07, system: 7e-07}},
		{"ldap(3)", 8, 38.4, 133.1, 37, work{user: 4e-07, system: 4e-07}},
	}},
	"4.17.12": {waiterMiB: 30.6, processes: []sambaProcess{ // Debian 12
		{"samba", 0, 48.1, 136.7, 48, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 31.8, 136.7, 24, work{user: 5e-07, system: 5e-07}},
		{"rpc[master]", 1, 37.3, 136.7, 37, work{user: 6e-07, system: 6e-07}},
		{"smbd", 2, 62.3, 142.3, 40, work{user: 1e-06, system: 1e-06, write: 5}},
		{"nbt[master]", 1, 38.3, 136.7, 31, work{user: 0, system: 0}},
		{"rpc(0)", 3, 38.2, 101.8, 35, work{user: 0.0002, system: 0.0001, write: 11982}},
		{"wrepl[master]", 1, 31.6, 136.7, 27, work{user: 6e-07, system: 6e-07}},
		{"rpc(1)", 3, 31.4, 101.4, 18, work{user: 6e-07, system: 6e-07}},
		{"ldap[master]", 1, 40.6, 136.7, 50, work{user: 7e-07, system: 7e-07}},
		{"rpc(2)", 3, 31.4, 101.4, 19, work{user: 6e-07, system: 6e-07}},
		{"cldap[master]", 1, 38.7, 136.7, 35, work{user: 2e-06, system: 2e-06}},
		{"rpc(3)", 3, 31.4, 101.4, 20, work{user: 7e-07, system: 7e-07}},
		{"kdc[master]", 1, 32.8, 136.7, 56, work{user: 7e-07, system: 7e-07}},
		{"drepl[master]", 1, 38.8, 136.7, 35, work{user: 0.0001, system: 6e-05}},
		{"kdc(0)", 13, 39.5, 136.7, 41, work{user: 5e-07, system: 5e-07}},
		{"winbindd[master]", 1, 31.8, 136.7, 40, work{user: 7e-07, system: 7e-07}},
		{"kdc(1)", 13, 39.5, 136.7, 42, work{user: 6e-07, system: 6e-07}},
		{"ntp_signd[master]", 1, 36.9, 136.7, 40, work{user: 5e-07, system: 5e-07}},
		{"winbindd", 16, 58.5, 137.1, 31, work{user: 5e-06, system: 5e-06, write: 5}},
		{"kdc(2)", 13, 39.5, 136.7, 43, work{user: 4e-07, system: 4e-07}},
		{"kcc[master]", 1, 45.4, 136.7, 41, work{user: 0, system: 1e-05}},
		{"kdc(3)", 13, 39.5, 136.7, 44, work{user: 4e-07, system: 4e-07}},
		{"dnsupdate[master]", 1, 37.0, 136.7, 43, work{user: 0, system: 9e-06, write: 14}},
		{"dns[master]", 1, 38.8, 137.1, 50, work{user: 6e-07, system: 6e-07}},
		{"smbd-notifyd", 4, 42.2, 141.0, 32, work{user: 3e-07, system: 3e-07}},
		{"cleanupd", 4, 37.9, 141.0, 32, work{user: 3e-07, system: 3e-07}},
		{"winbindd domain", 19, 43.9, 137.6, 32, work{user: 4e-07, system: 4e-07}},
		{"ldap(0)", 9, 36.9, 135.4, 34, work{user: 6e-07, system: 6e-07}},
		{"ldap(1)", 9, 36.9, 135.4, 35, work{user: 8e-07, system: 8e-07}},
		{"ldap(2)", 9, 36.9, 135.4, 36, work{user: 6e-07, system: 6e-07}},
		{"ldap(3)", 9, 36.9, 135.4, 37, work{user: 5e-07, system: 5e-07}},
	}},
	"4.18.6": {plain: true, partial: true, waiterMiB: 30.3, processes: []sambaProcess{ // RHEL 9.3
		{"samba", 0, 48.2, 138.7, 0, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 31.8, 138.7, 0, work{user: 4e-07, system: 4e-07}},
		{"rpc[master]", 1, 36.8, 138.7, 0, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 62.6, 145.1, 0, work{}},
		{"nbt[master]", 1, 36.6, 138.7, 0, work{}},
		{"rpc(0)", 3, 32.5, 103.4, 0, work{user: 5e-07, system: 5e-07}},
		{"wrepl[master]", 1, 31.7, 138.7, 0, work{user: 2e-06, system: 2e-06}},
		{"ldap[master]", 1, 38.2, 138.7, 0, work{user: 4e-07, system: 4e-07}},
		{"rpc(1)", 3, 31.6, 103.4, 0, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 36.1, 138.7, 0, work{user: 6e-07, system: 6e-07}},
		{"kdc[master]", 1, 43.7, 140.0, 0, work{user: 6e-07, system: 6e-07}},
		{"drepl[master]", 1, 37.0, 138.7, 0, work{user: 8e-05, system: 8e-05}},
		{"krb5kdc", 11, 51.0, 135.1, 0, work{user: 1e-07, system: 1e-07}},
		{"rpc(2)", 3, 31.6, 103.4, 0, work{user: 4e-07, system: 4e-07}},
		{"winbindd[master]", 1, 31.8, 138.7, 0, work{user: 4e-07, system: 4e-07}},
		{"rpc(3)", 3, 31.6, 103.4, 0, work{user: 4e-07, system: 4e-07}},
		{"ntp_signd[master]", 1, 35.9, 138.7, 0, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 15, 58.8, 140.0, 0, work{user: 4e-06, system: 4e-06}},
		{"kcc[master]", 1, 43.7, 138.7, 0, work{user: 4e-06, system: 4e-06}},
		{"dnsupdate[master]", 1, 35.8, 138.7, 0, work{}},
		{"dns[master]", 1, 37.8, 139.1, 0, work{user: 7e-07, system: 7e-07}},
		{"smbd-notifyd", 4, 41.1, 143.1, 0, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 4, 36.6, 143.1, 0, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 18, 42.7, 140.0, 0, work{user: 3e-07, system: 3e-07}},
		{"wb-idmap", 18, 43.8, 140.9, 0, work{user: 4e-07, system: 4e-07}},
		{"ldap(0)", 8, 35.8, 137.5, 0, work{user: 9e-07, system: 9e-07}},
		{"ldap(1)", 8, 35.8, 137.5, 0, work{user: 5e-07, system: 5e-07}},
		{"ldap(2)", 8, 35.8, 137.5, 0, work{user: 4e-07, system: 4e-07}},
		{"ldap(3)", 8, 35.8, 137.5, 0, work{user: 5e-07, system: 5e-07}},
	}},
	"4.19.4": {plain: true, partial: true, waiterMiB: 30.7, processes: []sambaProcess{ // RHEL 9.4
		{"samba", 0, 49.0, 140.3, 0, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 32.0, 140.3, 0, work{user: 4e-07, system: 4e-07}},
		{"rpc[master]", 1, 36.6, 140.3, 0, work{user: 6e-07, system: 6e-07}},
		{"smbd", 2, 63.8, 147.5, 0, work{}},
		{"nbt[master]", 1, 36.2, 140.3, 0, work{}},
		{"rpc(0)", 3, 32.7, 104.7, 0, work{user: 2e-06, system: 2e-06}},
		{"wrepl[master]", 1, 31.8, 140.3, 0, work{user: 2e-06, system: 2e-06}},
		{"rpc(1)", 3, 31.7, 104.7, 0, work{user: 1e-06, system: 1e-06}},
		{"ldap[master]", 1, 37.7, 140.3, 0, work{user: 4e-07, system: 4e-07}},
		{"rpc(2)", 3, 31.7, 104.7, 0, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 35.8, 140.3, 0, work{user: 4e-07, system: 4e-07}},
		{"rpc(3)", 3, 31.7, 104.7, 0, work{user: 4e-07, system: 4e-07}},
		{"kdc[master]", 1, 42.3, 140.3, 0, work{user: 7e-07, system: 7e-07}},
		{"drepl[master]", 1, 36.4, 140.3, 0, work{user: 7e-05, system: 7e-05}},
		{"krb5kdc", 13, 51.3, 135.1, 0, work{user: 1e-07, system: 1e-07}},
		{"winbindd[master]", 1, 32.0, 140.3, 0, work{user: 4e-07, system: 4e-07}},
		{"ntp_signd[master]", 1, 35.6, 140.3, 0, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 16, 58.9, 141.4, 0, work{user: 4e-06, system: 4e-06}},
		{"kcc[master]", 1, 44.2, 140.3, 0, work{user: 5e-06, system: 5e-06}},
		{"dnsupdate[master]", 1, 35.6, 140.3, 0, work{}},
		{"dns[master]", 1, 37.3, 140.7, 0, work{user: 6e-07, system: 6e-07}},
		{"smbd-notifyd", 4, 36.6, 144.5, 0, work{user: 2e-07, system: 2e-07}},
		{"smbd-cleanupd", 4, 36.5, 144.5, 0, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 18, 37.8, 141.4, 0, work{user: 4e-07, system: 4e-07}},
		{"wb-idmap", 18, 38.1, 141.4, 0, work{user: 3e-07, system: 3e-07}},
		{"ldap(0)", 9, 35.5, 139.0, 0, work{user: 2e-06, system: 2e-06}},
		{"ldap(1)", 9, 35.5, 139.0, 0, work{user: 5e-07, system: 5e-07}},
		{"ldap(2)", 9, 35.5, 139.0, 0, work{user: 4e-07, system: 4e-07}},
		{"ldap(3)", 9, 35.5, 139.0, 0, work{user: 4e-07, system: 4e-07}},
	}},
	"4.19.9": {plain: true, waiterMiB: 31.5, processes: []sambaProcess{ // Fedora 39
		{"samba", 0, 51.5, 143.8, 48, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 32.8, 143.8, 24, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 63.8, 149.5, 41, work{user: 0, system: 3e-06, write: 5}},
		{"rpc[master]", 1, 37.7, 143.8, 37, work{user: 0, system: 2e-06}},
		{"nbt[master]", 1, 38.7, 143.8, 33, work{user: 0, system: 0}},
		{"rpc(0)", 4, 39.1, 108.6, 35, work{user: 0.0002, system: 8e-05, write: 11211}},
		{"wrepl[master]", 1, 32.6, 143.8, 27, work{user: 7e-07, system: 7e-07}},
		{"ldap[master]", 1, 39.7, 143.8, 50, work{user: 6e-07, system: 6e-07}},
		{"rpc(1)", 4, 32.4, 108.2, 18, work{user: 1e-06, system: 1e-06}},
		{"cldap[master]", 1, 38.7, 143.8, 35, work{user: 2e-06, system: 2e-06}},
		{"rpc(2)", 4, 32.4, 108.2, 19, work{user: 7e-07, system: 7e-07}},
		{"kdc[master]", 1, 44.6, 143.8, 44, work{user: 6e-07, system: 6e-07}},
		{"drepl[master]", 1, 40.1, 143.8, 35, work{user: 0.0001, system: 3e-05}},
		{"rpc(3)", 4, 32.4, 108.2, 20, work{user: 5e-07, system: 5e-07}},
		{"krb5kdc", 12, 53.5, 138.2, 19, work{user: 2e-07, system: 2e-07}},
		{"winbindd[master]", 1, 32.8, 143.8, 40, work{user: 8e-07, system: 8e-07}},
		{"ntp_signd[master]", 1, 37.6, 143.8, 40, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 16, 59.7, 144.4, 33, work{user: 5e-06, system: 5e-06, write: 5}},
		{"kcc[master]", 1, 43.8, 143.8, 41, work{user: 0, system: 8e-06}},
		{"dnsupdate[master]", 1, 37.6, 143.8, 43, work{user: 4e-06, system: 4e-06, write: 23}},
		{"dns[master]", 1, 39.0, 144.2, 50, work{user: 4e-07, system: 4e-07}},
		{"smbd-notifyd", 3, 38.5, 147.5, 32, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 18, 40.2, 144.4, 32, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 3, 38.3, 147.5, 32, work{user: 3e-07, system: 3e-07}},
		{"wb-idmap", 18, 40.7, 144.4, 32, work{user: 5e-07, system: 5e-07}},
		{"ldap(0)", 8, 37.5, 142.6, 34, work{user: 6e-07, system: 6e-07}},
		{"ldap(1)", 8, 37.5, 142.6, 35, work{user: 7e-07, system: 7e-07}},
		{"ldap(2)", 8, 37.5, 142.6, 36, work{user: 5e-07, system: 5e-07}},
		{"ldap(3)", 8, 37.5, 142.6, 37, work{user: 4e-07, system: 4e-07}},
	}},
}
