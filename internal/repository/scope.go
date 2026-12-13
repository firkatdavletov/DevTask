package repository

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/inputs"
)

func AssertScope(cfg inputs.Config, paths []string) error {
	allow, err := patterns(cfg.AllowPaths)
	if err != nil {
		return err
	}
	deny, err := patterns(cfg.DenyPaths)
	if err != nil {
		return err
	}
	for _, name := range paths {
		matches := func(pattern *regexp.Regexp) bool { return pattern.MatchString(name) }
		if !slices.ContainsFunc(allow, matches) {
			return fmt.Errorf("Путь вне allow_paths: %s", name)
		}
		if slices.ContainsFunc(deny, matches) {
			return fmt.Errorf("Путь запрещён deny_paths: %s", name)
		}
	}
	return nil
}

// Like fnmatchcase, wildcards cross slashes and newlines, and backslashes
// are literal. Go's path.Match treats all three differently.
func patterns(globs []string) ([]*regexp.Regexp, error) {
	result := make([]*regexp.Regexp, 0, len(globs))
	for _, glob := range globs {
		var re strings.Builder
		re.WriteString("(?s)^")
		runes := []rune(glob)
		for i := 0; i < len(runes); i++ {
			switch runes[i] {
			case '*':
				if i == 0 || runes[i-1] != '*' {
					re.WriteString(".*")
				}
			case '?':
				re.WriteByte('.')
			case '[':
				i += writeClass(&re, runes[i+1:])
			default:
				re.WriteString(regexp.QuoteMeta(string(runes[i])))
			}
		}
		re.WriteByte('$')
		pattern, err := regexp.Compile(re.String())
		if err != nil {
			return nil, err
		}
		result = append(result, pattern)
	}
	return result, nil
}

// A leading '!' negates the class, and a leading ']' is a member. An
// unmatched '[' is literal. Emit code points so punctuation stays literal.
func writeClass(re *strings.Builder, rest []rune) int {
	start := 0
	if len(rest) > 0 && rest[0] == '!' {
		start++
	}
	end := start
	if end < len(rest) && rest[end] == ']' {
		end++
	}
	for end < len(rest) && rest[end] != ']' {
		end++
	}
	if end == len(rest) {
		re.WriteString(`\[`)
		return 0
	}
	var members strings.Builder
	for i := start; i < end; i++ {
		if i+2 < end && rest[i+1] == '-' {
			if rest[i] <= rest[i+2] {
				fmt.Fprintf(&members, `\x{%x}-\x{%x}`, rest[i], rest[i+2])
			}
			i += 2
		} else {
			fmt.Fprintf(&members, `\x{%x}`, rest[i])
		}
	}
	if members.Len() == 0 {
		if start == 1 {
			re.WriteByte('.')
		} else {
			re.WriteString(`[^\x{0}-\x{10ffff}]`)
		}
	} else {
		re.WriteByte('[')
		if start == 1 {
			re.WriteByte('^')
		}
		re.WriteString(members.String())
		re.WriteByte(']')
	}
	return end + 1
}
