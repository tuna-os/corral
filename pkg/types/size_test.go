package types

import "testing"

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"20G": 20 << 30, "20Gi": 20 << 30, "20GiB": 20 << 30, " 20gb ": 20 << 30, "20480M": 20 << 30,
		"512K": 512 << 10, "2T": 2 << 40, "1.5G": 3 << 29, "0.5Ti": 1 << 39, "1073741824": 1 << 30,
	} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "G", "0", "0G", "-5G", "20X", "20G 30G", "1.G", "1e3G", "99999999999T"} {
		if got, err := ParseSize(bad); err == nil {
			t.Errorf("ParseSize(%q) = %d, want an error", bad, got)
		}
	}
}
