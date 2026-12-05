package gh

import (
	"fmt"
	"strings"
	"unicode"
)

// scopeQualifiers widen a GitHub search beyond one repository.
var scopeQualifiers = map[string]bool{"repo": true, "org": true, "user": true, "owner": true}

// SanitizeSearch checks a --search query before the command scopes it to
// the authorized repository (the forge adds repo:OWNER/NAME). It rejects
// qualifiers that select other repositories in any letter case, with any
// prefix such as "-" (exclusion) or "(", and inside quoted or escaped
// forms, and returns the query unchanged otherwise.
func SanitizeSearch(query string) (string, error) {
	if len(query) > 1024 {
		return "", fmt.Errorf("search query is longer than 1024 characters")
	}
	for _, r := range query {
		if unicode.IsControl(r) && r != '\t' {
			return "", fmt.Errorf("search query contains a control character")
		}
	}
	// Normalize: lower-case, drop quotes and backslashes, and treat any
	// punctuation other than ':' as a token boundary.
	var b strings.Builder
	for _, r := range strings.ToLower(query) {
		switch {
		case r == '"' || r == '\'' || r == '\\' || r == '`' ||
			(r > unicode.MaxASCII && (unicode.IsSpace(r) || unicode.Is(unicode.Cf, r))):
			// Removed so `"repo":x` or `re\po:x` cannot hide a qualifier.
		case r == ':' || r == '：' || r == '﹕' || r == '꞉':
			b.WriteRune(':')
		case r == '_' || r == '.':
			b.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	for _, token := range strings.Fields(b.String()) {
		name, _, ok := strings.Cut(token, ":")
		if !ok {
			continue
		}
		if scopeQualifiers[name] || scopeQualifiers[foldConfusables(name)] {
			return "", fmt.Errorf("search qualifier %q is not allowed: searches are limited to the current repository", name+":")
		}
	}
	return query, nil
}

// foldConfusables maps look-alike letters (fullwidth and similar forms) to
// ASCII so "ｒｅｐｏ:" cannot pass as an unknown word that the search
// service normalizes into a qualifier.
func foldConfusables(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'ａ' && r <= 'ｚ':
			r = r - 'ａ' + 'a'
		case r >= 'Ａ' && r <= 'Ｚ':
			r = r - 'Ａ' + 'a'
		case r > unicode.MaxASCII:
			r = unicode.ToLower(unicode.SimpleFold(r))
		}
		b.WriteRune(r)
	}
	return b.String()
}
