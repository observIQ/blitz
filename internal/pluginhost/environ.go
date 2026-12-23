package pluginhost

import (
	"slices"
	"strings"
)

// inherited are the variables a plugin gets from Blitz's own environment: what
// programs need to find their files and to use the user's locale. All others
// stay behind, because Blitz is configured through variables, and some of those
// are credentials.
var inherited = map[bool][]string{
	false: {
		"PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "TZ", "LANG", "LANGUAGE", "SSL_CERT_FILE", "SSL_CERT_DIR",
	},
	true: {
		"PATH", "PATHEXT", "COMSPEC", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "TEMP", "TMP", "TZ",
		"USERNAME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA",
		"PROGRAMFILES", "PROGRAMFILES(X86)", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
	},
}

// inheritedFrom picks the inherited variables out of environ.
func inheritedFrom(environ []string, windows bool) []string {
	var kept []string
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if windows { // Names are not case-sensitive there.
			name = strings.ToUpper(name)
		}
		if slices.Contains(inherited[windows], name) || !windows && strings.HasPrefix(name, "LC_") {
			kept = append(kept, entry)
		}
	}
	return kept
}
