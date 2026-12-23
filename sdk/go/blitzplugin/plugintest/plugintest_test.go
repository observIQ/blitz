package plugintest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/observiq/blitz/sdk/go/blitzplugin"
	"github.com/observiq/blitz/sdk/go/blitzplugin/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recorder is a test that notes its failures.
type recorder struct {
	testing.TB
	failures []string
}

type fatal struct{}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	panic(fatal{})
}

// failuresOf returns how a test fails, after its cleanup.
func failuresOf(t *testing.T, test func(testing.TB)) []string {
	r := &recorder{}
	t.Run("recorded", func(t *testing.T) {
		r.TB = t
		defer func() {
			if cause := recover(); cause != nil {
				assert.Equal(t, fatal{}, cause)
			}
		}()
		test(r)
	})
	return r.failures
}

func plugin(stop error) blitzplugin.Plugin {
	return blitzplugin.Plugin{Name: "a", Effector: &blitzplugin.Effector{
		Start: func(context.Context) error { return nil },
		Stop:  func(context.Context) error { return stop },
	}}
}

func TestFailures(t *testing.T) {
	for _, test := range []struct {
		message string
		run     func(testing.TB)
	}{
		{"no capability", func(t testing.TB) { plugintest.New(t, blitzplugin.Plugin{Name: "a"}) }},
		{"configuration", func(t testing.TB) {
			_ = plugintest.New(t, plugin(nil)).Initialize(map[string]any{"a": struct{}{}})
		}},
		{"still busy", func(t testing.TB) {
			host := plugintest.New(t, plugin(errors.New("still busy")))
			_ = host.Initialize(nil)
			_ = host.Start()
		}},
	} {
		failures := failuresOf(t, test.run)
		require.Len(t, failures, 1, test.message)
		assert.Contains(t, failures[0], test.message)
	}
	assert.Empty(t, failuresOf(t, func(t testing.TB) {
		host := plugintest.New(t, plugin(nil))
		assert.NoError(t, host.Initialize(nil))
		assert.NoError(t, host.Start())
	}))
}

// Each test gets an environment of its own, since tests change it.
func TestEnvironmentIsNotShared(t *testing.T) {
	plugintest.Environment().Systems[0].Hostname = "changed"
	assert.Equal(t, "web-01", plugintest.Environment().GetSystems()[0].GetHostname())
}

func TestEnvironmentWithoutDomain(t *testing.T) {
	with, without := plugintest.Environment(), plugintest.EnvironmentWithoutDomain()
	assert.Equal(t, "windows", with.GetDomain().GetType())
	assert.Nil(t, without.GetDomain())
	for i, u := range without.GetUsers() {
		assert.Empty(t, u.GetUpn())
		assert.Equal(t, with.GetUsers()[i].GetEmail(), u.GetEmail())
	}
	for i, s := range without.GetSystems() {
		assert.Empty(t, s.GetDomain())
		assert.Equal(t, with.GetSystems()[i].GetFqdn(), s.GetFqdn())
	}
	assert.Equal(t, with.GetDnsSuffix(), without.GetDnsSuffix())
}
