package datagen

import (
	"cmp"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildArchs returns the architectures that builds of rel are for, in the order of the
// file. When no build names one, it is "".
func buildArchs(rel *osReleaseRow) []Arch {
	var out []Arch
	for _, b := range rel.Builds {
		if !slices.Contains(out, b.Arch) {
			out = append(out, b.Arch)
		}
	}
	return out
}

// supportEnds says when support ends, with the end of the paid one in brackets.
func supportEnds(l osLife) string {
	ends := cmp.Or(l.SupportEnds.String(), "not published")
	if !l.PaidSupportEnds.IsZero() {
		ends += " (" + l.PaidSupportEnds.String() + ")"
	}
	return ends
}

// osReleaseTable renders the releases for docs/os-releases.md.
func osReleaseTable(c *osCatalog) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nThe data is from %s.\n", c.AsOf)
	for _, f := range c.Families {
		names := map[string]bool{}
		title := f.Name
		for _, rel := range f.Releases {
			if name := cmp.Or(rel.Name, f.Name); !names[name] {
				names[name] = true
				title = cmp.Or(title, map[string]string{"windows_server": "Windows Server", familyWindowsClient: "Windows"}[f.ID], name)
			}
		}
		fmt.Fprintf(&b, "\n### %s (`%s`)\n\n| Version | Released | Support ends | Builds | Sources |\n|---------|----------|--------------|--------|---------|\n", title, f.ID)
		for _, rel := range f.Releases {
			builds := "none known, so no machine runs it"
			if len(rel.Builds) > 0 {
				var ranges []string
				for _, own := range buildArchs(rel) {
					arch := own
					if own == "" { // the builds are for every architecture
						arch = archs[slices.IndexFunc(archs, func(a Arch) bool { return f.runsOn(rel, a) })]
					}
					text := func(b *osBuild) string {
						o := f.info(rel, b, arch)
						if f.OS == OSWindows || o.BuildID == "" {
							return "`" + o.Version + "`"
						}
						return "`" + o.BuildID + "`"
					}
					of := f.buildsFor(rel, arch)
					span := text(of[0])
					if last := text(of[len(of)-1]); last != span {
						span += " to " + last
					}
					if own != "" {
						span += " (" + string(own) + ")"
					}
					ranges = append(ranges, span)
				}
				builds = strings.Join(ranges, ", ")
			}
			var sources []string
			for i, s := range rel.Sources {
				sources = append(sources, fmt.Sprintf("[%d](%s)", i+1, s))
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", rel.ID, rel.Released, supportEnds(rel.osLife), builds, strings.Join(sources, " "))
		}
		var notes []string
		for _, l := range f.Lines {
			var sources []string
			for i, s := range l.Sources {
				sources = append(sources, fmt.Sprintf("[%d](%s)", i+1, s))
			}
			notes = append(notes, fmt.Sprintf("- All of `%s`: released %s, support ends %s. Sources: %s", l.ID, l.Released, supportEnds(l.osLife), strings.Join(sources, " ")))
		}
		for _, rel := range f.Releases {
			if rel.Note != "" {
				notes = append(notes, fmt.Sprintf("- `%s`: %s", rel.ID, rel.Note))
			}
			if rel.FilesBuild != "" {
				notes = append(notes, fmt.Sprintf("- `%s`: its files have the build `%s`.", rel.ID, rel.FilesBuild))
			}
		}
		if f.ListedOnly {
			notes = append(notes, "- Machines run it only where [`environment.os_mix`](environment.md#choosing-the-operating-systems) lists it.")
		}
		if len(notes) > 0 {
			fmt.Fprintf(&b, "\n%s\n", strings.Join(notes, "\n"))
		}
	}
	return b.String() + "\n"
}

// The document lists the releases of the file. Set UPDATE_DOCS to write it again.
func TestOSReleasesAreDocumented(t *testing.T) {
	const page = "../../docs/os-releases.md"
	const begin, end = "<!-- releases: written by a test, see \"Changing the releases\" -->\n", "<!-- end of releases -->"
	data, err := os.ReadFile(page)
	require.NoError(t, err)
	// A checkout on Windows can have other line ends.
	before, rest, ok := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), begin)
	require.True(t, ok)
	table, after, ok := strings.Cut(rest, end)
	require.True(t, ok)
	want := osReleaseTable(osReleases())
	if os.Getenv("UPDATE_DOCS") != "" {
		require.NoError(t, os.WriteFile(page, []byte(before+begin+want+end+after), 0o600))
		return
	}
	require.Equal(t, want, table, "see \"Changing the releases\" in the document")
	for _, f := range osReleases().Families {
		for _, rel := range f.Releases {
			require.Contains(t, table, "| `"+rel.ID+"` | "+rel.Released.String())
			for _, s := range rel.Sources {
				require.Contains(t, table, "]("+s+")")
			}
		}
	}
}

// The examples of OS values are ones that a machine can have. An update of the releases
// drops old builds, so an example can go out of date.
func TestExamplesOfOSValuesExist(t *testing.T) {
	exist := map[string]bool{}
	for _, f := range osReleases().Families {
		for _, rel := range f.Releases {
			for _, arch := range archs {
				for _, b := range f.buildsFor(rel, arch) {
					o := f.info(rel, b, arch)
					for attr, value := range map[string]string{"name": o.Name, "version": o.Version, "build_id": o.BuildID, "description": o.Description} {
						exist[attr+" "+value] = true
					}
				}
			}
		}
	}
	attribute := regexp.MustCompile(`\bos\.(name|version|build_id|description)\b`)
	quoted := regexp.MustCompile("[\"`]([^\"`]+)[\"`]")
	for _, page := range []string{"../../docs/environment.md", "osrelease.go", "../../proto/blitz/environment/v1/environment.proto"} {
		data, err := os.ReadFile(page)
		require.NoError(t, err)
		found := 0
		for line := range strings.Lines(string(data)) {
			attr := attribute.FindStringSubmatch(line)
			if attr == nil || !strings.Contains(line, "e.g. ") && !strings.Contains(line, "such as ") {
				continue
			}
			for _, example := range quoted.FindAllStringSubmatch(line, -1) {
				if example[1] == attr[0] {
					continue
				}
				found++
				assert.True(t, exist[attr[1]+" "+example[1]], "%s: no machine has the %s %q, so take one from os_releases.json", page, attr[0], example[1])
			}
		}
		require.Positive(t, found, "examples in %s", page)
	}
}

// The document has the version of every product on each distribution.
func TestLinuxProgramsAreDocumented(t *testing.T) {
	data, err := os.ReadFile("../../docs/os-releases.md")
	require.NoError(t, err)
	for _, a := range slices.Concat(linuxServerApps, linuxWorkstationApps) {
		row := "| " + a.name + " |"
		for _, name := range []string{"Ubuntu", "Debian GNU/Linux", "Rocky Linux", "Fedora Linux"} {
			p, ok := ProgramOf(OSInfo{Type: OSLinux, Name: name}, ArchAMD64, a.name)
			require.True(t, ok, a.name)
			row += " " + p.Version() + " |"
		}
		require.Contains(t, string(data), row+"\n")
	}
}
