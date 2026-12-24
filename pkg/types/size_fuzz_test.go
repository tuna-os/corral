package types

import (
	"math"
	"math/big"
	"strings"
	"testing"
)

// ParseSize reads disk sizes people type into flags and forms. A malformed one
// must be an error, never a panic, and an accepted one must be a positive
// int64 of the size that was asked for: a wrong unit or an overflow would
// create or resize a disk to something else.
//
// Run longer with: go test -run xxx -fuzz FuzzParseSize ./pkg/types/
func FuzzParseSize(f *testing.F) {
	for _, seed := range []string{
		"", "G", "20G", "20Gi", "20GiB", "20gb", " 20g\t", "\n20 G", "20480M", "512k",
		"1.5T", "0.5Ti", "0.1", "1.G", ".5G", "1I", "1B",
		"0", "0G", "-5G", "+5G", "1e3", "1e3G", "0x10", "Inf", "NaN", "20X", "20G 30G",
		"9223372036854774784", "9223372036854775807", "9223372036854775808", "8388607T", "8388608T",
		"1.00000000000000000000000000001G",
		strings.Repeat("9", 400), strings.Repeat("9", 400) + "T",
		strings.Repeat("0", 400) + "1K", "0." + strings.Repeat("0", 400) + "1T",
	} {
		f.Add(seed)
	}
	units := map[byte]int64{'K': 1 << 10, 'M': 1 << 20, 'G': 1 << 30, 'T': 1 << 40}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := ParseSize(s)
		if err != nil {
			if got != 0 {
				t.Errorf("ParseSize(%q) = %d with error %v; want 0", s, got, err)
			}
			return
		}
		if got < 1 || got == math.MaxInt64 {
			t.Fatalf("ParseSize(%q) = %d, outside [1, MaxInt64)", s, got)
		}

		// Work the size out again in exact arithmetic.
		text := strings.ToUpper(strings.TrimSpace(s))
		number := strings.TrimRight(text, "KMGTIB")
		unit := int64(1)
		if suffix := text[len(number):]; suffix != "" && units[suffix[0]] != 0 {
			unit = units[suffix[0]]
		}
		want, ok := new(big.Rat).SetString(number)
		if !ok || strings.Trim(number, "0123456789.") != "" {
			t.Fatalf("ParseSize(%q) = %d, but %q is not a plain decimal number", s, got, number)
		}
		want.Mul(want, new(big.Rat).SetInt64(unit))

		// ParseSize goes through a float64, which is off by at most one part in
		// 2^53, and then rounds up to a whole byte.
		slack := new(big.Rat).Mul(want, big.NewRat(1, 1<<53))
		diff := new(big.Rat).Sub(new(big.Rat).SetInt64(got), want)
		tooSmall := diff.Cmp(new(big.Rat).Neg(slack)) < 0
		tooBig := diff.Cmp(new(big.Rat).Add(slack, big.NewRat(1, 1))) > 0
		if tooSmall || tooBig {
			t.Errorf("ParseSize(%q) = %d; want %s bytes, rounded up", s, got, want.FloatString(3))
		}
	})
}
