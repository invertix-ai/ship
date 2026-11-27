package core

import (
	"fmt"
	"sort"
	"strings"
)

// ParseDotenv parses dotenv text: KEY=value lines, optional "export ", # comments, single
// or double quoted values (double quotes support \n, \t, \" and \\ escapes, and may span
// lines), and inline " #" comments after unquoted values.
func ParseDotenv(text string) (map[string]string, error) {
	out := map[string]string{}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected KEY=value", i+1)
		}
		k = strings.TrimSpace(k)
		if !validEnvKey(k) {
			return nil, fmt.Errorf("line %d: invalid name %q", i+1, k)
		}
		v = strings.TrimLeft(v, " \t")
		switch {
		case strings.HasPrefix(v, `"`):
			body := v[1:]
			for !closesDouble(body) && i+1 < len(lines) {
				i++
				body += "\n" + lines[i]
			}
			end := closingDouble(body)
			if end < 0 {
				return nil, fmt.Errorf("line %d: unterminated quote", i+1)
			}
			out[k] = unescapeDouble(body[:end])
		case strings.HasPrefix(v, `'`):
			body := v[1:]
			end := strings.Index(body, `'`)
			if end < 0 {
				return nil, fmt.Errorf("line %d: unterminated quote", i+1)
			}
			out[k] = body[:end]
		default:
			if j := strings.Index(v, " #"); j >= 0 {
				v = v[:j]
			}
			out[k] = strings.TrimSpace(v)
		}
	}
	return out, nil
}

func closingDouble(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '"' {
			return i
		}
	}
	return -1
}

func closesDouble(s string) bool { return closingDouble(s) >= 0 }

func unescapeDouble(s string) string {
	r := strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\"`, `"`, `\\`, `\`)
	return r.Replace(s)
}

// FormatDotenv renders vars as sorted dotenv text with quoting where needed.
func FormatDotenv(vars map[string]string) string {
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		v := vars[k]
		if strings.ContainsAny(v, " \t\n\"'#\\$") || v == "" {
			v = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(v) + `"`
		}
		sb.WriteString(k + "=" + v + "\n")
	}
	return sb.String()
}
