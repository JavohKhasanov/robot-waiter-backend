// Package i18n holds user-facing text in several languages. Text is stored
// as jsonb keyed by locale, so adding a language needs no migration.
package i18n

import (
	"database/sql/driver"
	"encoding/json"
	"regexp"
	"strings"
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

// Value stores Text as a JSON object. Without it the database driver would
// write a nil Text as SQL NULL instead of {}.
func (t Text) Value() (driver.Value, error) {
	b, err := t.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return string(b), nil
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

// Clean trims every value and keeps only the given locales with text.
func (t Text) Clean(locales []string) Text {
	out := Text{}
	for _, l := range locales {
		if v := strings.TrimSpace(t[l]); v != "" {
			out[l] = v
		}
	}
	return out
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
