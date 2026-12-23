package datagen

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// HostRequirement narrows which of the environment's hosts a generator may
// describe, so an OS-limited generator is never handed a host it could not run
// on (Windows Event Log on a Linux box, say). The zero value accepts any system.
type HostRequirement struct {
	// OS restricts selection to systems of this OS. Empty accepts any OS.
	OS OSType
	// Roles restricts selection to systems of one of these roles. Empty
	// accepts any role.
	Roles []SystemRole
	// Apps restricts selection to systems that run applications, for
	// generators describing server software.
	Apps bool
	// Applications restricts selection to systems whose Applications include
	// every one of these names.
	Applications []string
	// Optional marks a host that nobody is known to need. It is there like any other,
	// except with an OS mix that lists no system for it or has no machine left.
	Optional bool
}

// Merge returns the requirement a system must meet to satisfy both r and o, or
// an error saying why no system can.
func (r HostRequirement) Merge(o HostRequirement) (HostRequirement, error) {
	if r.OS != "" && o.OS != "" && r.OS != o.OS {
		return HostRequirement{}, fmt.Errorf("one needs %s and the other %s", r.OS, o.OS)
	}
	roles := slices.Clone(r.Roles)
	switch {
	case len(r.Roles) == 0:
		roles = slices.Clone(o.Roles)
	case len(o.Roles) > 0:
		roles = slices.DeleteFunc(roles, func(role SystemRole) bool { return !slices.Contains(o.Roles, role) })
		if len(roles) == 0 {
			return HostRequirement{}, fmt.Errorf("one needs a %s and the other a %s", roleList(r.Roles), roleList(o.Roles))
		}
	}
	apps := slices.Clone(r.Applications)
	for _, a := range o.Applications {
		if !slices.Contains(apps, a) {
			apps = append(apps, a)
		}
	}
	m := HostRequirement{OS: cmp.Or(r.OS, o.OS), Roles: roles, Apps: r.Apps || o.Apps, Applications: apps}
	if !m.runnable() {
		return HostRequirement{}, m.notRunnable()
	}
	return m, nil
}

// NeedsController reports whether only a domain controller meets r.
func (r HostRequirement) NeedsController() bool {
	return len(r.Roles) > 0 && !slices.ContainsFunc(r.Roles, func(role SystemRole) bool { return role != RoleDC })
}

// NeedsWindowsController reports whether only a domain controller with Windows meets r.
func (r HostRequirement) NeedsWindowsController() bool {
	return r.NeedsController() && r.OS == OSWindows
}

// overlaps reports whether some system could meet both r and o.
func (r HostRequirement) overlaps(o HostRequirement) bool {
	_, err := r.Merge(o)
	return err == nil
}

// runnable reports whether some OS and role r allows can run the applications
// it needs.
func (r HostRequirement) runnable() bool {
	if !r.Apps && len(r.Applications) == 0 {
		return true
	}
	roles := r.Roles
	if len(roles) == 0 {
		roles = []SystemRole{RoleServer, RoleWorkstation, RoleDC, RoleRouter}
	}
	oses := []OSType{r.OS}
	if r.OS == "" {
		oses = slices.Collect(maps.Keys(simulatableOSes))
	}
	for _, os := range oses {
		for _, role := range roles {
			if r.runsOn(os, role) {
				return true
			}
		}
	}
	return false
}

// runsOn reports whether an os/role host can run the applications r needs.
func (r HostRequirement) runsOn(os OSType, role SystemRole) bool {
	templates := appTemplates(os, role)
	if r.Apps && len(templates) == 0 {
		return false
	}
	for _, name := range r.Applications {
		if !slices.ContainsFunc(templates, func(t appTemplate) bool { return t.name == name }) {
			return false
		}
		if other := notBeside[name]; other != "" && slices.Contains(r.Applications, other) {
			return false
		}
	}
	return true
}

func (r HostRequirement) notRunnable() error {
	host := roleList(r.Roles)
	if r.OS != "" {
		host = string(r.OS) + " " + host
	}
	apps := "applications"
	if len(r.Applications) > 0 {
		apps = strings.Join(r.Applications, " and ")
	}
	return fmt.Errorf("no %s runs %s", host, apps)
}

// Describe returns what r asks for in words, such as "a linux server that runs nginx".
func (r HostRequirement) Describe() string {
	host := roleList(r.Roles)
	if r.OS != "" {
		host = string(r.OS) + " " + host
	}
	article := "a "
	if strings.ContainsRune("aeiou", rune(host[0])) {
		article = "an "
	}
	switch {
	case len(r.Applications) > 0:
		host += " that runs " + strings.Join(r.Applications, " and ")
	case r.Apps:
		host += " that runs applications"
	}
	return article + host
}

func roleList(roles []SystemRole) string {
	if len(roles) == 0 {
		return "host"
	}
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	return strings.Join(names, " or ")
}

func (r HostRequirement) accepts(s *SystemIdentity) bool {
	if r.OS != "" && s.OSInfo.Type != r.OS {
		return false
	}
	if r.Apps && len(appTemplates(s.OSInfo.Type, s.Role)) == 0 {
		return false
	}
	for _, name := range r.Applications {
		if !s.runs(name) {
			return false
		}
	}
	return len(r.Roles) == 0 || slices.Contains(r.Roles, s.Role)
}

// runs reports whether s has the named application installed.
func (s *SystemIdentity) runs(application string) bool {
	return slices.ContainsFunc(s.Applications, func(a *ApplicationIdentity) bool { return a.Name == application })
}

// Programs returns the applications of s, each name once. A host can have two versions
// of a runtime, but relationships, accounts and failures go by the name. The first one
// counts, as it does for the version that an upgrade starts from.
func (s *SystemIdentity) Programs() []*ApplicationIdentity {
	var out []*ApplicationIdentity
	seen := map[string]bool{}
	for _, a := range s.Applications {
		if !seen[a.Name] {
			seen[a.Name] = true
			out = append(out, a)
		}
	}
	return out
}

func (s *SystemIdentity) runsService(name string) bool {
	return slices.ContainsFunc(s.Services, func(v *ServiceIdentity) bool { return v.Name == name })
}

// runtimes run a program. They are not a service themselves.
var runtimes = map[string]bool{appDotNET: true, AppNodeJS: true, AppOpenJDK: true, appIBMJava: true}

// IsRuntime reports whether the named application is a language runtime.
func IsRuntime(app string) bool { return runtimes[app] }

// Program returns the software on s that the user's own program runs in, which is what
// a deploy restarts: the language runtime installed first, or IIS on a server without
// one. It is "" when s has neither.
func (s *SystemIdentity) Program() string {
	program := ""
	for _, a := range s.Applications {
		if IsRuntime(a.Name) {
			return a.Name
		}
		if a.Name == appIIS {
			program = appIIS
		}
	}
	return program
}
