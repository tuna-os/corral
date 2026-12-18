package vmtest

import "testing"

func TestDerivedTag(t *testing.T) {
	if got := DerivedTag("gate"); got != "localhost/corral-vmtest/gate:latest" {
		t.Errorf("DerivedTag = %q", got)
	}
}
