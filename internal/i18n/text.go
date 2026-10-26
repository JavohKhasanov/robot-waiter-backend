// Package i18n holds user-facing text in several languages. Text is stored
// as jsonb keyed by locale, so adding a language needs no migration.
package i18n

import (
	"encoding/json"
	"regexp"
)

// Text maps a locale ("uz", "ru", "en") to a string.
type Text map[string]string

// MarshalJSON keeps nil Text as {} so it satisfies the jsonb object checks.
func (t Text) MarshalJSON() ([]byte, error) {
	if t == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(map[string]string(t))
}

// Get returns the text for locale, then fallback, then any non-empty value.
func (t Text) Get(locale, fallback string) string {
	if s := t[locale]; s != "" {
		return s
	}
	if s := t[fallback]; s != "" {
		return s
	}
	for _, s := range t {
		if s != "" {
			return s
		}
	}
	return ""
}

// Has reports whether t has a non-empty value for locale.
func (t Text) Has(locale string) bool {
	return t[locale] != ""
}

var localeRe = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)

// ValidLocale accepts BCP 47 style tags such as "uz", "ru", "uz-Cyrl".
func ValidLocale(s string) bool {
	return localeRe.MatchString(s)
}
