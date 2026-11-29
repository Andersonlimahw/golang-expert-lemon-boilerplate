package domain

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Amount limits. The PostgreSQL column is NUMERIC(19, 2): 17 integer digits
// and 2 decimals. Amounts are held as exact minor units (cents) in a uint64,
// which covers the whole column range (max 9_999_999_999_999_999_999 cents).
const (
	MaxAmountIntegerDigits = 17
	MaxDescriptionLength   = 255
	maxAmountInputLength   = 64
	maxAmountMinorUnits    = uint64(9_999_999_999_999_999_999)
)

// decimalPattern accepts JSON-style decimal literals only: optional minus,
// digits, optional fraction, optional exponent of at most three digits. The
// exponent bound keeps big.Rat work small for hostile input.
var decimalPattern = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

// Amount is an exact, positive monetary amount canonicalized to scale 2.
type Amount struct {
	minorUnits uint64
}

// ParseAmount parses an exact decimal string (never a float), rounds it to two
// decimals with HALF_UP, and requires the rounded value to be at least 0.01
// and to fit NUMERIC(19, 2).
func ParseAmount(raw string) (Amount, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return Amount{}, validationError("Amount is required")
	}
	if len(text) > maxAmountInputLength || !decimalPattern.MatchString(text) {
		return Amount{}, validationError("Amount must be a decimal number")
	}
	value, ok := new(big.Rat).SetString(text)
	if !ok {
		return Amount{}, validationError("Amount must be a decimal number")
	}
	// The reference validates the raw request value (@DecimalMin("0.01"))
	// before canonicalizing, so 0.005 is rejected rather than rounded up.
	if value.Cmp(minimumAmount) < 0 {
		return Amount{}, validationError("Amount must be at least 0.01")
	}
	// HALF_UP for a positive value: floor(x*100) plus one when the discarded
	// remainder is at least one half.
	scaled := new(big.Int).Mul(value.Num(), big.NewInt(100))
	quotient, remainder := new(big.Int).QuoRem(scaled, value.Denom(), new(big.Int))
	if new(big.Int).Lsh(remainder, 1).Cmp(value.Denom()) >= 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	if quotient.Sign() <= 0 {
		return Amount{}, validationError("Amount must be at least 0.01")
	}
	if !quotient.IsUint64() || quotient.Uint64() > maxAmountMinorUnits {
		return Amount{}, validationError(fmt.Sprintf(
			"Amount must have at most %d integer digits and 2 decimals", MaxAmountIntegerDigits))
	}
	return Amount{minorUnits: quotient.Uint64()}, nil
}

// MinorUnits returns the amount in cents.
func (a Amount) MinorUnits() uint64 { return a.minorUnits }

// IsZero reports whether a is the zero value (never a valid amount).
func (a Amount) IsZero() bool { return a.minorUnits == 0 }

// String returns the canonical scale-2 representation, e.g. "10.00".
func (a Amount) String() string {
	return fmt.Sprintf("%d.%02d", a.minorUnits/100, a.minorUnits%100)
}

var minimumAmount = big.NewRat(1, 100)

// Currency is a trimmed, upper-case ISO 4217 currency code.
type Currency string

// ParseCurrency mirrors the reference's two validation layers: the raw value
// must be exactly three characters (checked before trimming, like the request
// DTO's @Size), and the trimmed, upper-cased code must be a known ISO 4217
// code (like java.util.Currency.getInstance in the domain).
func ParseCurrency(raw string) (Currency, error) {
	if strings.TrimSpace(raw) == "" {
		return "", validationError("Currency is required")
	}
	if utf8.RuneCountInString(raw) != 3 {
		return "", validationError("Currency must be a 3-letter ISO code")
	}
	code := strings.ToUpper(strings.TrimSpace(raw))
	if _, ok := iso4217Codes[code]; !ok {
		return "", validationError("Invalid ISO 4217 currency code")
	}
	return Currency(code), nil
}

// String returns the code.
func (c Currency) String() string { return string(c) }

// Money is an exact amount in a currency.
type Money struct {
	amount   Amount
	currency Currency
}

// NewMoney parses and canonicalizes an amount and a currency.
func NewMoney(rawAmount, rawCurrency string) (Money, error) {
	amount, err := ParseAmount(rawAmount)
	if err != nil {
		return Money{}, err
	}
	currency, err := ParseCurrency(rawCurrency)
	if err != nil {
		return Money{}, err
	}
	return Money{amount: amount, currency: currency}, nil
}

// Amount returns the canonical amount.
func (m Money) Amount() Amount { return m.amount }

// Currency returns the canonical currency.
func (m Money) Currency() Currency { return m.currency }

// IsZero reports whether m is the zero value.
func (m Money) IsZero() bool { return m.amount.IsZero() || m.currency == "" }

// String returns "<amount> <currency>".
func (m Money) String() string { return m.amount.String() + " " + string(m.currency) }

// ValidateDescription checks the optional description: valid UTF-8 and at most
// 255 characters counted as UTF-16 code units, like the reference's @Size on a
// Java String (a supplementary-plane rune counts as two). It is not trimmed; an
// empty description means "absent".
func ValidateDescription(description string) error {
	if !utf8.ValidString(description) {
		return validationError("Description must be valid UTF-8")
	}
	units := 0
	for _, r := range description {
		units += utf16.RuneLen(r)
	}
	if units > MaxDescriptionLength {
		return validationError(fmt.Sprintf("Description must not exceed %d characters", MaxDescriptionLength))
	}
	return nil
}
