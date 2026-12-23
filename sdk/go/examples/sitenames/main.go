// Command sitenames is a Blitz plugin that replaces the hostnames of the simulated
// environment with ones of the form site-role-number, such as chi-srv-0042. It is the
// example of a plugin that overrides something built in. README.md explains it.
package main

import (
	"context"
	"fmt"
	"regexp"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
)

type settings struct {
	Site string `json:"site"`
}

// Windows computer names end after 15 characters. Five for the site, four for the role
// and four digits leave the names of 9999 machines whole.
var sitePattern = regexp.MustCompile(`^[a-z0-9]{1,5}$`)

func readSettings(config blitzplugin.Config) (settings, error) {
	s := settings{Site: "hq"}
	if err := config.Decode(&s); err != nil {
		return s, err
	}
	if !sitePattern.MatchString(s.Site) {
		return s, blitzplugin.ConfigErrorf("site has to be 1 to 5 lowercase letters and digits, not %q", s.Site)
	}
	return s, nil
}

// initialize reads the settings only to find mistakes. An instance of Blitz that gets
// its environment from another one never calls contribute.
func initialize(_ context.Context, req *blitzplugin.InitializeRequest) error {
	_, err := readSettings(req.Config)
	return err
}

// contribute runs before initialize, and more than once. So it keeps nothing, and makes
// each name only from the machine it is for.
func contribute(_ context.Context, req *blitzplugin.ContributeRequest) (*blitzplugin.Contribution, error) {
	s, err := readSettings(req.Config)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(req.NameSubjects))
	for i, subject := range req.NameSubjects {
		// Without a name, the machine keeps the one it has.
		if code := roleCode(subject); code != "" {
			names[i] = fmt.Sprintf("%s-%s-%04d", s.Site, code, subject.GetIndex()+1)
		}
	}
	return &blitzplugin.Contribution{Names: names}, nil
}

// roleCode returns the code for what a machine does, or nothing for one that this plugin
// does not know, such as a kind that a later version of Blitz adds.
func roleCode(subject *pluginv1.NameSubject) string {
	switch machine := subject.GetSubject().(type) {
	case *pluginv1.NameSubject_System:
		return map[string]string{"server": "srv", "workstation": "ws", "dc": "dc", "router": "rtr"}[machine.System.GetRole()]
	case *pluginv1.NameSubject_NetworkSystem:
		return deviceRole(machine.NetworkSystem)
	case *pluginv1.NameSubject_ObjectStore:
		return "obj"
	case *pluginv1.NameSubject_BackupAppliance:
		return "bkp"
	case *pluginv1.NameSubject_HciNode:
		return "hci"
	case *pluginv1.NameSubject_Mainframe:
		return "mf"
	case *pluginv1.NameSubject_EdgeGateway:
		return "edge"
	}
	return ""
}

// deviceRole goes by the most specific thing that a device does, since a firewall
// routes as well.
func deviceRole(device *environmentv1.NetworkSystem) string {
	switch {
	case device.GetLoadBalancing() != nil:
		return "lb"
	case device.GetFirewall() != nil:
		return "fw"
	case device.GetWireless() != nil:
		return "wlc"
	case device.GetL2Switching() != nil:
		return "sw"
	}
	return "rtr"
}

func plugin() blitzplugin.Plugin {
	return blitzplugin.Plugin{
		Name:       "site-names",
		Version:    "1.0.0",
		Initialize: initialize,
		DatagenProvider: &blitzplugin.DatagenProvider{
			Contributes: []blitzplugin.Claim{blitzplugin.OverrideClaim("naming.hostname")},
			Contribute:  contribute,
		},
	}
}

func main() {
	blitzplugin.Serve(plugin())
}
