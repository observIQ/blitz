package blitzplugin

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	pluginv1 "github.com/observiq/blitz/proto/blitz/plugin/v1"
)

// interfaceVersion is the version of blitz.plugin that the SDK serves.
const interfaceVersion = 1

var (
	namePattern    = regexp.MustCompile(`^[a-z0-9-]+$`)
	typeURLPattern = regexp.MustCompile(`^type\.googleapis\.com/[A-Za-z_]\w*(\.[A-Za-z_]\w*)*$`)

	surfaceFamilies = []string{"seed", "value", "naming", "environment", "identity"}
)

// describe returns the declaration of a plugin, or everything that is wrong with
// it.
func describe(p Plugin) (*pluginv1.DescribeResponse, error) {
	var errs []error
	wrong := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	check := func(field string, empty, unset bool, function string) {
		if empty {
			wrong("%s is empty", field)
		}
		if unset {
			wrong("%s is not set", function)
		}
	}
	checkURL := func(url string) {
		if !typeURLPattern.MatchString(url) {
			wrong("%q is not a type URL: TypeURL returns the one of a message", url)
		}
	}

	if !namePattern.MatchString(p.Name) {
		wrong("Name has to be lowercase letters, digits and hyphens, not %q", p.Name)
	}
	if !utf8.ValidString(p.Version) {
		wrong("Version is not valid UTF-8: %q", p.Version)
	}
	resp := &pluginv1.DescribeResponse{InterfaceVersions: []uint32{interfaceVersion}, Name: p.Name, Version: p.Version}
	if c := p.Producer; c != nil {
		check("Producer.Produces", len(c.Produces) == 0, c.Produce == nil, "Producer.Produce")
		resp.Producer = &pluginv1.ProducerCapability{TypeUrls: slices.Clone(c.Produces)}
		for _, url := range c.Produces {
			checkURL(url)
		}
	}
	if c := p.Output; c != nil {
		check("Output.Delivers", len(c.Delivers) == 0, c.Deliver == nil, "Output.Deliver")
		resp.Output = &pluginv1.OutputCapability{TypeUrls: slices.Clone(c.Delivers)}
		for _, url := range c.Delivers {
			checkURL(url)
		}
	}
	if c := p.Translator; c != nil {
		check("Translator.Translates", len(c.Translates) == 0, c.Translate == nil, "Translator.Translate")
		resp.Translator = &pluginv1.TranslatorCapability{}
		for _, pair := range c.Translates {
			checkURL(pair.From)
			checkURL(pair.To)
			if pair.From == pair.To {
				wrong("Translator.Translates has %q on both sides", pair.From)
			}
			resp.Translator.Translations = append(resp.Translator.Translations,
				&pluginv1.Translation{FromTypeUrl: pair.From, ToTypeUrl: pair.To})
		}
	}
	if c := p.Effector; c != nil {
		check("", false, c.Start == nil, "Effector.Start")
		check("", false, c.Stop == nil, "Effector.Stop")
		resp.Effector = &pluginv1.EffectorCapability{}
	}
	if c := p.DatagenProvider; c != nil {
		check("DatagenProvider.Contributes", len(c.Contributes) == 0, c.Contribute == nil, "DatagenProvider.Contribute")
		resp.DatagenProvider = &pluginv1.DatagenProviderCapability{}
		for _, claim := range c.Contributes {
			if err := claim.check(); err != nil {
				errs = append(errs, err)
			}
			resp.DatagenProvider.Claims = append(resp.DatagenProvider.Claims,
				&pluginv1.SurfaceClaim{Surface: claim.Surface, Mode: claim.Mode})
		}
	}
	if c := p.PushAdapter; c != nil {
		check("", false, c.Encode == nil, "PushAdapter.Encode")
		check("", false, c.Start == nil, "PushAdapter.Start")
		check("", false, c.Stop == nil, "PushAdapter.Stop")
	}
	if p.Producer == nil && p.Output == nil && p.Translator == nil && p.Effector == nil && p.DatagenProvider == nil {
		wrong("the plugin has no capability: set Producer, Output, Translator, Effector, DatagenProvider or PushAdapter")
	}
	return resp, errors.Join(errs...)
}

func (c Claim) check() error {
	family, member, _ := strings.Cut(c.Surface, ".")
	switch {
	case !slices.Contains(surfaceFamilies, family) || member == "" || !utf8.ValidString(member):
		return fmt.Errorf("%q is not a surface: it has to be one of %s, a dot and a member",
			c.Surface, strings.Join(surfaceFamilies, ", "))
	case c.Mode != ModeAdd && c.Mode != ModeOverride:
		return fmt.Errorf("the claim on %q needs a mode: use AddClaim or OverrideClaim", c.Surface)
	case c.Mode == ModeAdd && (family == "seed" || family == "naming" || c.Surface == "environment.domain"):
		return fmt.Errorf("%q holds one answer, so it can only be overridden", c.Surface)
	case c.Mode == ModeOverride && family == "identity":
		return fmt.Errorf("%q has nothing built in, so it can only be added to", c.Surface)
	}
	return nil
}
