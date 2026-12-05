package shell

import "strings"

// usesUTF8Locale resolves character classification using the virtual
// environment. An unset locale uses UTF-8, the workspace's text encoding.
func usesUTF8Locale(env map[string]string) bool {
	for _, name := range [...]string{"LC_ALL", "LC_CTYPE", "LANG"} {
		value := env[name]
		if value == "" {
			continue
		}
		value, _, _ = strings.Cut(value, "@")
		if _, encoding, ok := strings.Cut(value, "."); ok {
			value = encoding
		}
		return strings.EqualFold(value, "UTF-8") || strings.EqualFold(value, "UTF8")
	}
	return true
}
