package filegen

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// timeParts has the parts of a date or a time that a directive stands for: year, month,
// day, weekday (w), hour, minute (M), second, fraction (f), and am or pm (p).
var timeParts = map[string]string{
	"%Y": "y", "%y": "y",
	"%m": "m", "%o": "m", "%q": "m", "%b": "m", "%h": "m", "%B": "m",
	"%d": "d", "%e": "d", "%g": "d",
	"%a": "w", "%A": "w",
	"%H": "h", "%I": "h", "%l": "h",
	"%M": "M", "%S": "s",
	"%N": "f", "%3N": "f", "%6N": "f", "%L": "f", "%f": "f",
	"%p": "p", "%P": "p",
	"%F": "ymd", "%x": "ymd",
	"%T": "hMs", "%X": "hMs", "%R": "hM", "%r": "hMsp",
	"%S.%s": "sf", "%S,%s": "sf", "%T.%s": "hMsf", "%T,%s": "hMsf", "%X.%s": "hMsf", "%X,%s": "hMsf",
	"%c": "wmdhMsy",
}

var (
	// samePoint matches the text between two directives of the same point in time.
	samePoint = regexp.MustCompile(`^(?:T|[^\pL\pN%]{0,3})$`)

	// zone matches the text behind a time that can say it is in UTC, with a fraction that is
	// written out in front of it. The groups are Z, UTC or GMT, the offset, and the text
	// right behind.
	zone = regexp.MustCompile(`^(?:[.,][0-9]+)?(?:( ?Z)| ?[\[(]?(UTC|GMT)| ?)( ?[+-][0-9]+(?::[0-9]+)?)?( ?%:*z|[^ ]?)`)

	zeroOffset = regexp.MustCompile(`^ ?(?:\+00|[+-]00:?00)$`)
)

// utcZone returns the length of the text that says that the time in front of it is in UTC,
// or 0.
func utcZone(text string) int {
	// Most directives have only a separator behind them.
	if text == "" || !strings.ContainsRune(".,Z +-[(UG", rune(text[0])) {
		return 0
	}
	m := zone.FindStringSubmatch(text)
	z, name, offset, behind := m[1], m[2], m[3], m[4]
	next, _ := utf8.DecodeRuneInString(behind)
	switch {
	case z != "":
		// Zone, or behind a space Z-Wave or the drive Z:, is another word.
		if unicode.IsLetter(next) || offset == "" && z == " Z" && (behind == "-" || behind == ":") {
			return 0
		}
		return len(m[0]) - len(offset) - len(behind)
	case name != "":
		// GMTuno is GMT with other text behind it, and GMTB is not.
		if strings.ContainsAny(offset, "123456789") || strings.HasSuffix(behind, "z") && len(behind) > 1 ||
			offset == "" && unicode.IsUpper(next) {
			return 0
		}
	case !zeroOffset.MatchString(offset):
		return 0
	}
	return len(m[0]) - len(behind)
}

// utcDirectives reports which of the directives at the given places belong to a time that
// the text says is in UTC. A point in time ends where one of its parts comes again, so a
// local time and one in UTC can stand side by side.
func utcDirectives(line string, at [][]int) []bool {
	utc := make([]bool, len(at))
	for i, d := range at {
		zoneLen := utcZone(line[d[1]:])
		if zoneLen == 0 {
			continue
		}
		seen := ""
		first := i
		for ; first >= 0 && !utc[first]; first-- {
			parts := timeParts[line[at[first][0]:at[first][1]]]
			if parts == "" || strings.ContainsAny(seen, parts) ||
				first < i && !samePoint.MatchString(line[at[first][1]:at[first+1][0]]) {
				break
			}
			seen += parts
		}
		if !strings.Contains(seen, "h") {
			continue // a date alone has no zone
		}
		// The date can come behind the zone, but not the one of another time.
		last := i
		for gap := d[1] + zoneLen; last+1 < len(at) && samePoint.MatchString(line[gap:at[last+1][0]]); gap = at[last][1] {
			parts := timeParts[line[at[last+1][0]:at[last+1][1]]]
			if parts == "" {
				break
			}
			if strings.ContainsAny(seen, parts) {
				last = i
				break
			}
			seen += parts
			last++
		}
		for j := first + 1; j <= last; j++ {
			utc[j] = true
		}
	}
	return utc
}
