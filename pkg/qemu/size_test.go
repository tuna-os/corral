package qemu

import "testing"

func TestPlainSize(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "30Gi": "30G", "256Mi": "256M", "1TiB": "1T", "8GB": "8G",
		"20G": "20G", "512M": "512M", "4": "4", " 5Gi ": "5G", "junk": "junk",
	} {
		if got := plainSize(in); got != want {
			t.Errorf("plainSize(%q) = %q, want %q", in, got, want)
		}
	}
}
