package main

import (
	"regexp"
	"slices"
	"testing"

	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

// names asks the plugin for names, as Blitz does.
func names(t *testing.T, config map[string]any, subjects ...*pluginv1.NameSubject) ([]string, error) {
	t.Helper()
	values, err := structpb.NewStruct(config)
	require.NoError(t, err)
	resp, err := plugintest.New(t, plugin()).Contribute(&pluginv1.ContributeRequest{
		Seed: 7, Config: values, NameSubjects: subjects,
		Grants: []*pluginv1.SurfaceGrant{{Surface: "naming.hostname", Mode: blitzplugin.ModeOverride}},
	})
	return resp.GetNames(), err
}

func system(index uint64, role string) *pluginv1.NameSubject {
	return &pluginv1.NameSubject{
		Surface: "naming.hostname", Index: index, DefaultName: "thor-web-01",
		Subject: &pluginv1.NameSubject_System{System: &environmentv1.System{Hostname: "thor-web-01", Role: role}},
	}
}

func device(index uint64, device *environmentv1.NetworkSystem) *pluginv1.NameSubject {
	return &pluginv1.NameSubject{Index: index, Subject: &pluginv1.NameSubject_NetworkSystem{NetworkSystem: device}}
}

func TestConvention(t *testing.T) {
	got, err := names(t, map[string]any{"site": "chi"},
		system(0, "server"), system(1, "workstation"), system(2, "dc"), system(3, "router"),
		device(4, &environmentv1.NetworkSystem{LoadBalancing: &environmentv1.LoadBalancing{}, L2Switching: &environmentv1.L2Switching{}}),
		device(5, &environmentv1.NetworkSystem{Firewall: &environmentv1.Firewall{}, L3Routing: &environmentv1.L3Routing{}}),
		device(6, &environmentv1.NetworkSystem{Wireless: &environmentv1.Wireless{}}),
		device(7, &environmentv1.NetworkSystem{L2Switching: &environmentv1.L2Switching{}, L3Routing: &environmentv1.L3Routing{}}),
		device(8, &environmentv1.NetworkSystem{L3Routing: &environmentv1.L3Routing{}}),
		&pluginv1.NameSubject{Index: 9, Subject: &pluginv1.NameSubject_ObjectStore{ObjectStore: &environmentv1.ObjectStore{}}},
		&pluginv1.NameSubject{Index: 10, Subject: &pluginv1.NameSubject_BackupAppliance{BackupAppliance: &environmentv1.BackupAppliance{}}},
		&pluginv1.NameSubject{Index: 11, Subject: &pluginv1.NameSubject_HciNode{HciNode: &environmentv1.HciNode{}}},
		&pluginv1.NameSubject{Index: 12, Subject: &pluginv1.NameSubject_Mainframe{Mainframe: &environmentv1.Mainframe{}}},
		&pluginv1.NameSubject{Index: 13, Subject: &pluginv1.NameSubject_EdgeGateway{EdgeGateway: &environmentv1.EdgeGateway{}}},
		system(99_999, "server"),
	)
	require.NoError(t, err)
	require.Equal(t, []string{
		"chi-srv-0001", "chi-ws-0002", "chi-dc-0003", "chi-rtr-0004", "chi-lb-0005", "chi-fw-0006", "chi-wlc-0007",
		"chi-sw-0008", "chi-rtr-0009", "chi-obj-0010", "chi-bkp-0011", "chi-hci-0012", "chi-mf-0013", "chi-edge-0014",
		"chi-srv-100000",
	}, got)
}

// A later version of Blitz can have other kinds of machines, and other roles.
func TestUnknownMachinesKeepTheirName(t *testing.T) {
	got, err := names(t, nil, &pluginv1.NameSubject{Index: 1, DefaultName: "new-01"}, system(2, "quantum"))
	require.NoError(t, err)
	require.Equal(t, []string{"", ""}, got)
}

// TestNamesFollowFromTheSubject asks for a machine alone, among others, and in the
// opposite order. Blitz does the last of these with every answer.
func TestNamesFollowFromTheSubject(t *testing.T) {
	var fleet []*pluginv1.NameSubject
	for i := range uint64(20_000) {
		fleet = append(fleet, system(i, []string{"server", "workstation", "dc"}[i%3]))
	}
	all, err := names(t, nil, fleet...)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, n := range all {
		require.Regexp(t, regexp.MustCompile(`^hq-(srv|ws|dc)-\d{4,5}$`), n)
		require.False(t, seen[n], n)
		seen[n] = true
	}
	some, err := names(t, nil, fleet[:100]...)
	require.NoError(t, err)
	require.Equal(t, all[:100], some, "more machines leave the names of the others")
	slices.Reverse(fleet)
	reversed, err := names(t, nil, fleet...)
	require.NoError(t, err)
	slices.Reverse(reversed)
	require.Equal(t, all, reversed)
}

// If another instance of Blitz builds the environment, the plugin is not asked for
// names. So Initialize has to find a mistake as well.
func TestConfiguration(t *testing.T) {
	for _, config := range []map[string]any{
		{"site": ""}, {"site": "CHI"}, {"site": "chicago"}, {"site": "a-b"}, {"site": "\u00fc"}, {"site": 5}, {"sites": "chi"},
	} {
		_, err := names(t, config, system(0, "server"))
		require.Equal(t, codes.InvalidArgument, status.Code(err), "%v: %v", config, err)
		require.Equal(t, err.Error(), plugintest.New(t, plugin()).Initialize(config).Error())
	}
	require.NoError(t, plugintest.New(t, plugin()).Initialize(map[string]any{"site": "dc01"}))
}
