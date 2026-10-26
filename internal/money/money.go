// Package money describes currencies. Amounts are int64 in minor units of
// an ISO 4217 currency; the currency comes from restaurant settings and is
// never assumed.
package money

import "fmt"

// exponents lists ISO 4217 minor-unit digits for currencies we expect to
// sell into. Add a currency here before configuring a restaurant with it.
var exponents = map[string]int{
	"UZS": 2,
	"KZT": 2,
	"KGS": 2,
	"TJS": 2,
	"RUB": 2,
	"TRY": 2,
	"AED": 2,
	"USD": 2,
	"EUR": 2,
	"GBP": 2,
	"JPY": 0,
	"KRW": 0,
}

// Exponent returns how many minor-unit digits code has (UZS: 2, JPY: 0).
func Exponent(code string) (int, error) {
	e, ok := exponents[code]
	if !ok {
		return 0, fmt.Errorf("money: unsupported currency %q", code)
	}
	return e, nil
}
