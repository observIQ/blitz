package plugins

import (
	"fmt"
	"slices"
	"strings"

	"github.com/observiq/blitz/internal/config"
	"github.com/observiq/blitz/internal/datagen"
	environmentv1 "github.com/observiq/blitz/proto/blitz/environment/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The families of surfaces, each with the dot that ends it.
const (
	seedFamily        = "seed."
	valueFamily       = "value."
	environmentFamily = "environment."
	identityFamily    = "identity."
	profileFamily     = "profile."

	hostnameSurface = "naming.hostname"
)

// checkSurface says what a plugin can do with a surface, or why there is no such
// surface. docs/plugin-interface.md has the same list.
func checkSurface(surface string) (canAdd, canOverride bool, problem string) {
	unknown := fmt.Sprintf("Blitz has no surface %q", surface)
	family, member, _ := strings.Cut(surface, ".")
	switch family + "." {
	case seedFamily:
		if slices.Contains(config.SeedKeys(), member) {
			return false, true, ""
		}
	case valueFamily:
		if slices.Contains(datagen.UserValueNames(), member) {
			return true, true, ""
		}
	case environmentFamily:
		if part := datagen.Part(member); slices.Contains(datagen.Parts(), part) {
			return part != datagen.PartDomain, true, ""
		}
		field := (&environmentv1.Environment{}).ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(member))
		if field != nil && field.Number() >= firstOwnField && member != "extra_identities" {
			return false, false, fmt.Sprintf(
				"surface %q: Blitz derives it from the rest of the environment, so a plugin cannot change it", surface)
		}
	case identityFamily:
		// A type of the environment has a surface of its own.
		if !strings.HasPrefix(member, "blitz.environment.") && protoreflect.FullName(member).IsValid() {
			return true, false, ""
		}
	case profileFamily:
		return false, false, fmt.Sprintf("surface %q: Blitz has no behavior profiles yet", surface)
	}
	if surface == hostnameSurface {
		return false, true, ""
	}
	return false, false, unknown
}
