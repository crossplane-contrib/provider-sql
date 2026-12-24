package postgresql

import (
	"slices"
	"strings"

	"github.com/lib/pq"
)

// isQuotedListParameter returns true for the parameters whose value is a list
// of names. PostgreSQL stores such a value with each name quoted as an
// identifier if needed. These are the ones that pg_dump also handles specially
// (see variable_is_guc_list_quote), without those that only the server
// configuration can set.
func isQuotedListParameter(name string) bool {
	switch strings.ToLower(name) {
	case "local_preload_libraries", "output_plugin_libraries", "search_path", "session_preload_libraries", "temp_tablespaces":
		return true
	}
	return false
}

// ParameterValueLiteral returns value quoted for use in ALTER ROLE ... SET.
func ParameterValueLiteral(name, value string) string {
	if !isQuotedListParameter(name) {
		return pq.QuoteLiteral(unquote(strings.TrimSpace(value)))
	}
	elements := splitList(value)
	for i, e := range elements {
		elements[i] = pq.QuoteLiteral(e)
	}
	return strings.Join(elements, ",")
}

// ParameterUpToDate returns true if the observed value, as PostgreSQL stores
// it, is what setting the desired value results in.
func ParameterUpToDate(name, observed, desired string) bool {
	if !isQuotedListParameter(name) {
		return observed == desired || observed == unquote(strings.TrimSpace(desired))
	}
	return slices.Equal(splitList(observed), splitList(desired))
}

// splitList returns the unquoted elements of a comma separated list. An element
// that contains a comma must be quoted.
func splitList(value string) []string {
	var elements []string
	start := 0
	var quote rune // The quote that the current element starts with, if any.
	quoted := false
	for i, r := range value {
		switch {
		case quote == 0 && (r == '"' || r == '\'') && strings.TrimSpace(value[start:i]) == "":
			quote, quoted = r, true
		case r == quote:
			// A doubled quote ends and resumes the quoted part.
			quoted = !quoted
		case r == ',' && !quoted:
			elements = append(elements, unquote(strings.TrimSpace(value[start:i])))
			start, quote = i+1, 0
		}
	}
	return append(elements, unquote(strings.TrimSpace(value[start:])))
}

// unquote removes the single or double quotes around s. It returns s unchanged
// if there are none, or if they are not one pair, such as in "a", "b".
func unquote(s string) string {
	if len(s) < 2 || (s[0] != '"' && s[0] != '\'') || s[len(s)-1] != s[0] {
		return s
	}
	quote, inner := s[:1], s[1:len(s)-1]
	if strings.Contains(strings.ReplaceAll(inner, quote+quote, ""), quote) {
		return s
	}
	return strings.ReplaceAll(inner, quote+quote, quote)
}
