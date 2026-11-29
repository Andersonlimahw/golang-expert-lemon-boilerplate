package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestParseAmount(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantMsg string
	}{
		{name: "integer", raw: "10", want: "10.00"},
		{name: "scale two kept", raw: "10.50", want: "10.50"},
		{name: "scale one padded", raw: "10.5", want: "10.50"},
		{name: "minimum", raw: "0.01", want: "0.01"},
		{name: "below minimum before rounding", raw: "0.005", wantMsg: "Amount must be at least 0.01"},
		{name: "half up from minimum", raw: "0.015", want: "0.02"},
		{name: "below minimum after rounding", raw: "0.004", wantMsg: "Amount must be at least 0.01"},
		{name: "half up rounds away", raw: "12.345", want: "12.35"},
		{name: "half down truncates", raw: "12.344", want: "12.34"},
		{name: "float trap 2.675", raw: "2.675", want: "2.68"},
		{name: "float trap 1.005", raw: "1.005", want: "1.01"},
		{name: "carry into integer", raw: "9.995", want: "10.00"},
		{name: "long fraction rounds on third digit", raw: "1.00500000000000000000000000000001", want: "1.01"},
		{name: "long fraction below half", raw: "0.00499999999999999999999999999999", wantMsg: "Amount must be at least 0.01"},
		{name: "exponent", raw: "1e2", want: "100.00"},
		{name: "upper exponent with sign", raw: "1.5E+1", want: "15.00"},
		{name: "negative exponent", raw: "15e-1", want: "1.50"},
		{name: "leading zeros", raw: "007.10", want: "7.10"},
		{name: "surrounding whitespace", raw: " 3.30 ", want: "3.30"},
		{name: "largest NUMERIC(19,2)", raw: "99999999999999999.99", want: "99999999999999999.99"},
		{name: "largest after rounding down", raw: "99999999999999999.994", want: "99999999999999999.99"},
		{name: "rounding overflows precision", raw: "99999999999999999.995", wantMsg: "Amount must have at most 17 integer digits and 2 decimals"},
		{name: "eighteen integer digits", raw: "100000000000000000", wantMsg: "Amount must have at most 17 integer digits and 2 decimals"},
		{name: "huge exponent", raw: "1e999", wantMsg: "Amount must have at most 17 integer digits and 2 decimals"},
		{name: "tiny exponent", raw: "1e-999", wantMsg: "Amount must be at least 0.01"},
		{name: "zero", raw: "0", wantMsg: "Amount must be at least 0.01"},
		{name: "zero with scale", raw: "0.00", wantMsg: "Amount must be at least 0.01"},
		{name: "negative zero", raw: "-0", wantMsg: "Amount must be at least 0.01"},
		{name: "negative", raw: "-1.00", wantMsg: "Amount must be at least 0.01"},
		{name: "negative rounding to minimum", raw: "-0.005", wantMsg: "Amount must be at least 0.01"},
		{name: "empty", raw: "", wantMsg: "Amount is required"},
		{name: "blank", raw: "   ", wantMsg: "Amount is required"},
		{name: "letters", raw: "abc", wantMsg: "Amount must be a decimal number"},
		{name: "comma decimal", raw: "10,50", wantMsg: "Amount must be a decimal number"},
		{name: "plus sign", raw: "+1", wantMsg: "Amount must be a decimal number"},
		{name: "trailing dot", raw: "1.", wantMsg: "Amount must be a decimal number"},
		{name: "leading dot", raw: ".5", wantMsg: "Amount must be a decimal number"},
		{name: "hex", raw: "0x10", wantMsg: "Amount must be a decimal number"},
		{name: "fraction", raw: "1/3", wantMsg: "Amount must be a decimal number"},
		{name: "NaN", raw: "NaN", wantMsg: "Amount must be a decimal number"},
		{name: "infinity", raw: "Inf", wantMsg: "Amount must be a decimal number"},
		{name: "four digit exponent", raw: "1e1000", wantMsg: "Amount must be a decimal number"},
		{name: "underscore digits", raw: "1_000", wantMsg: "Amount must be a decimal number"},
		{name: "too many digits", raw: "1." + strings.Repeat("0", 64), wantMsg: "Amount must be a decimal number"},
		{name: "inner whitespace", raw: "1 0", wantMsg: "Amount must be a decimal number"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseAmount(tc.raw)
			if tc.wantMsg != "" {
				if err == nil {
					t.Fatalf("ParseAmount(%q) = %s, want error %q", tc.raw, got, tc.wantMsg)
				}
				if !errors.Is(err, ErrValidation) || err.Error() != tc.wantMsg {
					t.Fatalf("ParseAmount(%q) error = %v (kind %v), want validation %q", tc.raw, err, KindOf(err), tc.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseAmount(%q) unexpected error: %v", tc.raw, err)
			}
			if got.String() != tc.want {
				t.Fatalf("ParseAmount(%q) = %s, want %s", tc.raw, got, tc.want)
			}
		})
	}
}

func TestAmountMinorUnits(t *testing.T) {
	amount, err := ParseAmount("99999999999999999.99")
	if err != nil {
		t.Fatal(err)
	}
	if amount.MinorUnits() != 9_999_999_999_999_999_999 {
		t.Fatalf("minor units = %d", amount.MinorUnits())
	}
	small, _ := ParseAmount("0.01")
	if small.MinorUnits() != 1 || small.IsZero() {
		t.Fatalf("0.01 minor units = %d", small.MinorUnits())
	}
	if !(Amount{}).IsZero() {
		t.Fatal("zero Amount must report IsZero")
	}
}

func TestParseCurrency(t *testing.T) {
	tests := []struct {
		raw     string
		want    Currency
		wantMsg string
	}{
		{raw: "BRL", want: "BRL"},
		{raw: "brl", want: "BRL"},
		{raw: "uSd", want: "USD"},
		{raw: "  eur\t", wantMsg: "Currency must be a 3-letter ISO code"},
		{raw: "", wantMsg: "Currency is required"},
		{raw: "   ", wantMsg: "Currency is required"},
		{raw: "US", wantMsg: "Currency must be a 3-letter ISO code"},
		{raw: "USDT", wantMsg: "Currency must be a 3-letter ISO code"},
		{raw: "U1D", wantMsg: "Invalid ISO 4217 currency code"},
		{raw: "U D", wantMsg: "Invalid ISO 4217 currency code"},
		{raw: "ÄBC", wantMsg: "Invalid ISO 4217 currency code"},
		{raw: "ßab", wantMsg: "Invalid ISO 4217 currency code"},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			got, err := ParseCurrency(tc.raw)
			if tc.wantMsg != "" {
				if !errors.Is(err, ErrValidation) || err.Error() != tc.wantMsg {
					t.Fatalf("ParseCurrency(%q) = %q, %v; want validation %q", tc.raw, got, err, tc.wantMsg)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ParseCurrency(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestNewMoney(t *testing.T) {
	money, err := NewMoney("10", "brl")
	if err != nil {
		t.Fatal(err)
	}
	if money.String() != "10.00 BRL" || money.IsZero() {
		t.Fatalf("money = %s", money)
	}
	if _, err := NewMoney("-1", "BRL"); !errors.Is(err, ErrValidation) {
		t.Fatalf("negative amount error = %v", err)
	}
	if _, err := NewMoney("1", "BR"); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad currency error = %v", err)
	}
	if !(Money{}).IsZero() {
		t.Fatal("zero Money must report IsZero")
	}
}

func TestValidateDescription(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "absent", value: ""},
		{name: "ascii at limit", value: strings.Repeat("a", 255)},
		{name: "multibyte at limit counts characters", value: strings.Repeat("é", 255)},
		{name: "supplementary rune counts two utf16 units", value: strings.Repeat("😀", 128), wantErr: true},
		{name: "supplementary runes at utf16 limit", value: strings.Repeat("😀", 127) + "a"},
		{name: "ascii over limit", value: strings.Repeat("a", 256), wantErr: true},
		{name: "multibyte over limit", value: strings.Repeat("界", 256), wantErr: true},
		{name: "invalid utf8", value: "bad\xff", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateDescription(tc.value)
			if tc.wantErr != (err != nil) {
				t.Fatalf("ValidateDescription error = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrValidation) {
				t.Fatalf("error kind = %v", KindOf(err))
			}
		})
	}
}

func TestErrorKinds(t *testing.T) {
	cause := errors.New("db down")
	err := WrapError(ErrTransient, "try again", cause)
	if err.Error() != "try again" {
		t.Fatalf("message leaked cause: %q", err.Error())
	}
	if !errors.Is(err, ErrTransient) || !errors.Is(err, cause) {
		t.Fatal("wrapped error must match kind and cause")
	}
	if KindOf(err) != ErrTransient || KindOf(cause) != nil {
		t.Fatal("KindOf mismatch")
	}
	kinds := []error{ErrValidation, ErrNotFound, ErrForbidden, ErrConflict,
		ErrDeclined, ErrInvalidState, ErrTransient}
	for i, a := range kinds {
		for j, b := range kinds {
			if (i == j) != errors.Is(NewError(a, "x"), b) {
				t.Fatalf("kind %v vs %v distinctness broken", a, b)
			}
		}
	}
}
