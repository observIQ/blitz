package hostmetrics

import (
	"cmp"
	"strings"

	"github.com/observiq/blitz/internal/datagen"
)

// sambaController is what a Samba domain controller of one release runs, as a real one
// without clients showed it. Unlike elsewhere in the program tables, the sizes and costs
// are measurements. Where only the sum of the processor time is known, half of it counts
// as user time.
type sambaController struct {
	titles sambaTitles
	// partial marks a recording without the descriptors and the disk traffic. The
	// metrics of those are missing too.
	partial bool
	// waiterMiB is the resident memory of a process that waits for another.
	waiterMiB float64
	// processes are in the order of their start.
	processes []sambaProcess
}

// sambaTitles is which processes show what they do in place of their command line.
type sambaTitles int

const (
	// titleTasks is for the tasks of the samba program, as "samba: task[ldap] pre-fork
	// master". The children of smbd keep the command line.
	titleTasks sambaTitles = iota
	// titleNone is for a build in which every process keeps the command line.
	titleNone
	// titleAll is as titleTasks, but the children of smbd have a title too.
	titleAll
	// titleBare is as titleAll, without the name of the program in front.
	titleBare
)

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

var (
	sambaArgs       = []string{"-D", "--option=server role check:inhibit=yes", "--foreground"}
	smbdProcess     = processSpec{path: "/usr/sbin/smbd", args: sambaArgs}
	winbinddProcess = processSpec{path: "/usr/sbin/winbindd", args: sambaArgs}
)

// sambaPrograms are the processes that are no task of the samba program. A %s stands for
// the short name of the domain. {arch} is that of debianLibraries, since only Ubuntu has
// such a program. Programs in /usr/sbin are where the release has the samba program, except
// for krb5kdc, which is not a part of Samba.
var sambaPrograms = map[string]processSpec{
	"samba":         {title: "root process"},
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

// sambaChildTitles are the titles of the children of smbd and winbindd, by the name in
// sambaPrograms. The dot and the space at an end are there on a real machine too.
var sambaChildTitles = map[sambaTitles]map[string]string{
	titleAll: {
		"smbd-notifyd":  "smbd: notifyd .",
		"smbd-cleanupd": "smbd: cleanupd ",
		"wb[%s]":        "winbindd: domain child [%s]",
	},
	titleBare: {
		"smbd-notifyd":  "notifyd",
		"smbd-cleanupd": "cleanupd",
		"wb[%s]":        "domain child [%s]",
		"wb-idmap":      "idmap child",
	},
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
	controller := sambaControllers[rel.RecordedOn]
	inDomain := strings.NewReplacer("%s", cmp.Or(h.netBIOS, "WORKGROUP")).Replace
	var out []processSpec
	add := func(p processSpec) int {
		if p.path == "" {
			p.path = rel.Path
			switch controller.titles {
			case titleNone:
				p.title, p.args = "", []string{"--foreground", "--no-process-group"}
			case titleBare:
			default:
				p.title = "samba: " + p.title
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
			p.title = "task[" + task + "] pre-fork master"
		} else if task, worker, ok := strings.Cut(row.name, "("); ok {
			p.title = "task[" + task + "] pre-forked worker(" + worker
		}
		if file, ok := strings.CutPrefix(p.path, "/usr/sbin/"); ok && file != "krb5kdc" {
			p.path = strings.TrimSuffix(rel.Path, "samba") + file
		}
		p.title = cmp.Or(sambaChildTitles[controller.titles][row.name], p.title)
		name, _, _ := strings.Cut(row.name, " ")
		p.name, p.title, p.parent = kernelName(inDomain(name)), inDomain(p.title), at[row.parent]
		p.residentMiB, p.virtualMiB, p.files, p.idle = row.residentMiB, row.virtualMiB, row.files, row.idle
		if p.parent > 0 && out[p.parent-1].path == rel.Path {
			p.parent = add(processSpec{
				title: "tfork waiter process(%d)", waits: true, parent: p.parent,
				residentMiB: controller.waiterMiB, virtualMiB: controller.processes[0].virtualMiB, files: 2,
			})
		}
		at[i+1] = add(p)
	}
	return out
}

// sambaControllers has an entry for each release that a controller was recorded on, by
// datagen.SambaRelease.RecordedOn.
var sambaControllers = map[string]sambaController{
	"Debian GNU/Linux 11": {waiterMiB: 25.6, processes: []sambaProcess{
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
	"Debian GNU/Linux 12": {waiterMiB: 30.6, processes: []sambaProcess{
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
	"Debian GNU/Linux 13": {titles: titleAll, waiterMiB: 31.4, processes: []sambaProcess{
		{"samba", 0, 51.0, 147.2, 48, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 32.6, 147.2, 24, work{user: 4e-07, system: 4e-07}},
		{"rpc[master]", 1, 37.6, 147.2, 37, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 66.4, 155.7, 40, work{user: 9e-07, system: 9e-07}},
		{"nbt[master]", 1, 37.7, 147.2, 33, work{user: 5e-07, system: 5e-07}},
		{"rpc(0)", 3, 33.3, 111.6, 34, work{user: 1e-06, system: 1e-06}},
		{"wrepl[master]", 1, 32.5, 147.2, 27, work{user: 4e-07, system: 4e-07}},
		{"rpc(1)", 3, 32.2, 111.6, 18, work{user: 4e-07, system: 4e-07}},
		{"ldap[master]", 1, 41.4, 147.2, 51, work{user: 5e-07, system: 5e-07}},
		{"rpc(2)", 3, 32.2, 111.6, 19, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 36.8, 147.2, 34, work{user: 4e-07, system: 4e-07}},
		{"rpc(3)", 3, 32.2, 111.6, 20, work{user: 4e-07, system: 4e-07}},
		{"kdc[master]", 1, 33.0, 147.2, 54, work{user: 4e-07, system: 4e-07}},
		{"drepl[master]", 1, 38.4, 147.2, 35, work{user: 0.0001, system: 4e-05}},
		{"kdc(0)", 13, 39.0, 146.0, 36, work{user: 5e-07, system: 5e-07}},
		{"winbindd[master]", 1, 32.6, 147.2, 40, work{user: 4e-07, system: 4e-07}},
		{"kdc(1)", 13, 39.0, 146.0, 37, work{user: 5e-07, system: 5e-07}},
		{"ntp_signd[master]", 1, 36.6, 147.2, 40, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 16, 60.9, 148.2, 30, work{user: 5e-06, system: 5e-06}},
		{"kdc(2)", 13, 39.0, 146.0, 38, work{user: 4e-07, system: 4e-07}},
		{"kcc[master]", 1, 45.0, 147.2, 41, work{user: 3e-06, system: 3e-06}},
		{"kdc(3)", 13, 39.0, 146.0, 39, work{user: 4e-07, system: 4e-07}},
		{"dnsupdate[master]", 1, 36.6, 147.2, 43, work{user: 2e-06, system: 2e-06}},
		{"dns[master]", 1, 39.7, 147.6, 50, work{user: 9e-06, system: 0}},
		{"smbd-notifyd", 4, 37.8, 153.0, 31, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 4, 37.5, 153.0, 31, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 19, 41.1, 148.7, 31, work{user: 3e-07, system: 3e-07}},
		{"ldap(0)", 9, 36.5, 146.0, 35, work{user: 5e-07, system: 5e-07}},
		{"ldap(1)", 9, 36.5, 146.0, 36, work{user: 4e-07, system: 4e-07}},
		{"ldap(2)", 9, 36.5, 146.0, 37, work{user: 4e-07, system: 4e-07}},
		{"ldap(3)", 9, 36.5, 146.0, 38, work{user: 5e-07, system: 5e-07}},
	}},
	"Ubuntu 22.04.5": {waiterMiB: 30.3, processes: []sambaProcess{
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
	"Ubuntu 26.04.1": {titles: titleAll, waiterMiB: 31.4, processes: []sambaProcess{
		{"samba", 0, 53.6, 149.7, 50, work{user: 5e-07, system: 5e-07}},
		{"s3fs[master]", 1, 32.8, 149.7, 24, work{user: 5e-07, system: 5e-07}},
		{"rpc[master]", 1, 37.6, 149.7, 37, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 68.6, 157.6, 40, work{user: 0, system: 2e-06}},
		{"nbt[master]", 1, 37.9, 149.7, 33, work{user: 0, system: 0}},
		{"rpc(0)", 3, 33.3, 114.1, 34, work{user: 5e-07, system: 5e-07}},
		{"wrepl[master]", 1, 32.6, 149.7, 27, work{user: 4e-07, system: 4e-07}},
		{"rpc(1)", 3, 32.4, 114.1, 18, work{user: 5e-07, system: 5e-07}},
		{"ldap[master]", 1, 40.0, 149.7, 51, work{user: 5e-07, system: 5e-07}},
		{"rpc(2)", 3, 32.4, 114.1, 19, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 37.0, 149.7, 34, work{user: 4e-07, system: 4e-07}},
		{"kdc[master]", 1, 33.1, 149.7, 54, work{user: 4e-07, system: 4e-07}},
		{"rpc(3)", 3, 32.4, 114.1, 20, work{user: 5e-07, system: 5e-07}},
		{"drepl[master]", 1, 38.1, 149.7, 35, work{user: 9e-05, system: 2e-05}},
		{"kdc(0)", 12, 39.1, 148.5, 36, work{user: 4e-07, system: 4e-07}},
		{"ft_scanner[master]", 1, 37.1, 149.7, 37, work{user: 1e-07, system: 1e-07}},
		{"kdc(1)", 12, 39.1, 148.5, 37, work{user: 5e-07, system: 5e-07}},
		{"winbindd[master]", 1, 32.7, 149.7, 42, work{user: 5e-07, system: 5e-07}},
		{"kdc(2)", 12, 39.1, 148.5, 38, work{user: 4e-07, system: 4e-07}},
		{"ntp_signd[master]", 1, 36.8, 149.7, 42, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 18, 62.9, 150.2, 30, work{user: 0, system: 9e-06}},
		{"kdc(3)", 12, 39.1, 148.5, 39, work{user: 5e-07, system: 5e-07}},
		{"kcc[master]", 1, 45.3, 149.7, 43, work{user: 3e-06, system: 3e-06}},
		{"dnsupdate[master]", 1, 36.8, 149.7, 45, work{user: 2e-06, system: 2e-06}},
		{"dns[master]", 1, 39.7, 150.1, 52, work{user: 2e-06, system: 2e-06}},
		{"smbd-notifyd", 4, 38.0, 154.9, 31, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 4, 37.8, 154.9, 31, work{user: 2e-07, system: 2e-07}},
		{"wb[%s]", 21, 38.9, 150.7, 31, work{user: 3e-07, system: 3e-07}},
		{"ldap(0)", 9, 36.8, 148.5, 35, work{user: 5e-07, system: 5e-07}},
		{"ldap(1)", 9, 36.8, 148.5, 36, work{user: 5e-07, system: 5e-07}},
		{"ldap(2)", 9, 36.8, 148.5, 37, work{user: 5e-07, system: 5e-07}},
		{"ldap(3)", 9, 36.8, 148.5, 38, work{user: 5e-07, system: 5e-07}},
	}},
	"Rocky Linux 9.4": {titles: titleNone, partial: true, waiterMiB: 30.7, processes: []sambaProcess{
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
	"Rocky Linux 9.9": {titles: titleBare, waiterMiB: 31.1, processes: []sambaProcess{
		{"samba", 0, 50.8, 145.3, 50, work{user: 5e-07, system: 5e-07}},
		{"s3fs[master]", 1, 32.2, 145.3, 24, work{user: 4e-07, system: 4e-07}},
		{"rpc[master]", 1, 37.5, 145.3, 37, work{user: 5e-07, system: 5e-07}},
		{"smbd", 2, 64.6, 150.9, 41, work{user: 8e-07, system: 8e-07, write: 5}},
		{"nbt[master]", 1, 37.6, 145.3, 33, work{user: 2e-07, system: 2e-07}},
		{"rpc(0)", 3, 32.9, 109.7, 33, work{user: 4e-07, system: 4e-07}},
		{"wrepl[master]", 1, 32.1, 145.3, 27, work{user: 7e-07, system: 7e-07}},
		{"rpc(1)", 3, 32.0, 109.7, 18, work{user: 4e-07, system: 4e-07}},
		{"ldap[master]", 1, 39.1, 145.3, 51, work{user: 4e-07, system: 4e-07}},
		{"rpc(2)", 3, 32.0, 109.7, 19, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 36.8, 145.3, 34, work{user: 5e-07, system: 5e-07}},
		{"rpc(3)", 3, 32.0, 109.7, 20, work{user: 4e-07, system: 4e-07}},
		{"kdc[master]", 1, 43.9, 145.3, 45, work{user: 4e-07, system: 4e-07}},
		{"drepl[master]", 1, 37.9, 145.3, 35, work{user: 0.0001, system: 2e-05}},
		{"krb5kdc", 13, 53.6, 139.1, 19, work{user: 1e-07, system: 1e-07}},
		{"ft_scanner[master]", 1, 36.8, 145.3, 37, work{user: 1e-07, system: 1e-07}},
		{"winbindd[master]", 1, 32.2, 145.3, 42, work{user: 4e-07, system: 4e-07}},
		{"ntp_signd[master]", 1, 36.6, 145.3, 42, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 17, 61.4, 145.8, 32, work{user: 9e-06, system: 0, write: 5}},
		{"kcc[master]", 1, 45.3, 145.3, 43, work{user: 3e-06, system: 3e-06}},
		{"dnsupdate[master]", 1, 36.6, 145.3, 45, work{user: 2e-06, system: 2e-06}},
		{"dns[master]", 1, 38.9, 145.7, 52, work{user: 2e-06, system: 2e-06}},
		{"smbd-notifyd", 4, 37.6, 148.9, 31, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 4, 37.4, 148.9, 31, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 19, 39.1, 145.8, 31, work{user: 4e-07, system: 4e-07}},
		{"wb-idmap", 19, 40.1, 146.7, 31, work{user: 3e-07, system: 3e-07}},
		{"ldap(0)", 9, 36.5, 144.1, 35, work{user: 5e-07, system: 5e-07}},
		{"ldap(1)", 9, 36.5, 144.1, 36, work{user: 5e-07, system: 5e-07}},
		{"ldap(2)", 9, 36.5, 144.1, 37, work{user: 4e-07, system: 4e-07}},
		{"ldap(3)", 9, 36.5, 144.1, 38, work{user: 4e-07, system: 4e-07}},
	}},
	"Rocky Linux 10.3": {titles: titleBare, waiterMiB: 31.2, processes: []sambaProcess{
		{"samba", 0, 48.8, 144.1, 50, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 32.2, 144.1, 24, work{user: 4e-07, system: 4e-07}},
		{"rpc[master]", 1, 36.9, 144.1, 37, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 62.7, 149.9, 41, work{user: 8e-07, system: 8e-07, write: 5}},
		{"nbt[master]", 1, 37.2, 144.1, 33, work{user: 4e-07, system: 4e-07}},
		{"rpc(0)", 3, 32.8, 108.5, 33, work{user: 4e-07, system: 4e-07}},
		{"wrepl[master]", 1, 32.0, 144.1, 27, work{user: 5e-07, system: 5e-07}},
		{"rpc(1)", 3, 32.0, 108.5, 18, work{user: 5e-07, system: 5e-07}},
		{"ldap[master]", 1, 38.2, 144.1, 51, work{user: 4e-07, system: 4e-07}},
		{"rpc(2)", 3, 32.0, 108.5, 19, work{user: 4e-07, system: 4e-07}},
		{"cldap[master]", 1, 36.3, 144.1, 34, work{user: 4e-07, system: 4e-07}},
		{"rpc(3)", 3, 32.0, 108.5, 20, work{user: 6e-07, system: 6e-07}},
		{"kdc[master]", 1, 42.8, 144.2, 45, work{user: 4e-07, system: 4e-07}},
		{"drepl[master]", 1, 37.2, 144.1, 35, work{user: 0.0001, system: 2e-05}},
		{"krb5kdc", 13, 50.9, 138.0, 19, work{user: 1e-07, system: 1e-07}},
		{"ft_scanner[master]", 1, 36.4, 144.1, 37, work{user: 2e-07, system: 2e-07}},
		{"winbindd[master]", 1, 32.2, 144.1, 42, work{user: 5e-07, system: 5e-07}},
		{"ntp_signd[master]", 1, 36.1, 144.1, 42, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 17, 59.1, 144.7, 32, work{user: 4e-06, system: 4e-06, write: 5}},
		{"kcc[master]", 1, 44.6, 144.1, 43, work{user: 0, system: 6e-06}},
		{"dnsupdate[master]", 1, 36.1, 144.1, 45, work{user: 2e-06, system: 2e-06}},
		{"dns[master]", 1, 38.3, 144.5, 52, work{user: 2e-06, system: 2e-06}},
		{"smbd-notifyd", 4, 37.2, 147.8, 31, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 4, 36.9, 147.8, 31, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 19, 38.1, 144.7, 31, work{user: 3e-07, system: 3e-07}},
		{"wb-idmap", 19, 39.4, 145.7, 31, work{user: 3e-07, system: 3e-07}},
		{"ldap(0)", 9, 36.1, 142.9, 35, work{user: 7e-07, system: 7e-07}},
		{"ldap(1)", 9, 36.1, 142.9, 36, work{user: 4e-07, system: 4e-07}},
		{"ldap(2)", 9, 36.1, 142.9, 37, work{user: 6e-07, system: 6e-07}},
		{"ldap(3)", 9, 36.1, 142.9, 38, work{user: 4e-07, system: 4e-07}},
	}},
	"Fedora Linux 45": {titles: titleBare, waiterMiB: 32.0, processes: []sambaProcess{
		{"samba", 0, 53.1, 149.9, 50, work{user: 4e-07, system: 4e-07}},
		{"s3fs[master]", 1, 33.2, 149.9, 24, work{user: 5e-07, system: 5e-07}},
		{"rpc[master]", 1, 39.3, 149.9, 37, work{user: 4e-07, system: 4e-07}},
		{"smbd", 2, 67.6, 155.9, 40, work{user: 7e-07, system: 7e-07, write: 5}},
		{"nbt[master]", 1, 38.7, 149.9, 33, work{user: 5e-07, system: 5e-07}},
		{"rpc(0)", 3, 33.8, 114.3, 32, work{user: 5e-07, system: 5e-07}},
		{"wrepl[master]", 1, 33.1, 149.9, 27, work{user: 4e-07, system: 4e-07}},
		{"rpc(1)", 3, 32.9, 114.3, 16, work{user: 6e-07, system: 6e-07}},
		{"ldap[master]", 1, 40.4, 149.9, 51, work{user: 5e-07, system: 5e-07}},
		{"cldap[master]", 1, 37.9, 149.9, 34, work{user: 4e-07, system: 4e-07}},
		{"rpc(2)", 3, 32.9, 114.3, 16, work{user: 4e-07, system: 4e-07}},
		{"kdc[master]", 1, 45.7, 149.9, 45, work{user: 5e-07, system: 5e-07}},
		{"rpc(3)", 3, 32.9, 114.3, 16, work{user: 7e-07, system: 7e-07}},
		{"drepl[master]", 1, 39.2, 149.9, 35, work{user: 0.0001, system: 2e-05}},
		{"krb5kdc", 12, 55.0, 143.9, 19, work{user: 1e-07, system: 1e-07}},
		{"ft_scanner[master]", 1, 38.0, 149.9, 37, work{user: 2e-07, system: 2e-07}},
		{"winbindd[master]", 1, 33.2, 149.9, 42, work{user: 4e-07, system: 4e-07}},
		{"ntp_signd[master]", 1, 37.7, 149.9, 42, work{user: 4e-07, system: 4e-07}},
		{"winbindd", 17, 63.6, 150.6, 32, work{user: 9e-06, system: 0, write: 5}},
		{"kcc[master]", 1, 46.7, 149.9, 43, work{user: 0, system: 6e-06}},
		{"dnsupdate[master]", 1, 37.6, 149.9, 45, work{user: 2e-06, system: 2e-06}},
		{"dns[master]", 1, 40.2, 150.3, 52, work{user: 2e-06, system: 2e-06}},
		{"smbd-notifyd", 4, 38.8, 153.7, 31, work{user: 3e-07, system: 3e-07}},
		{"smbd-cleanupd", 4, 38.5, 153.7, 32, work{user: 3e-07, system: 3e-07}},
		{"wb[%s]", 19, 39.8, 150.6, 31, work{user: 4e-07, system: 4e-07}},
		{"wb-idmap", 19, 41.2, 151.6, 31, work{user: 4e-07, system: 4e-07}},
		{"ldap(0)", 9, 37.6, 148.7, 31, work{user: 5e-07, system: 5e-07}},
		{"ldap(1)", 9, 37.6, 148.7, 31, work{user: 5e-07, system: 5e-07}},
		{"ldap(2)", 9, 37.6, 148.7, 31, work{user: 5e-07, system: 5e-07}},
		{"ldap(3)", 9, 37.6, 148.7, 31, work{user: 5e-07, system: 5e-07}},
	}},
}
