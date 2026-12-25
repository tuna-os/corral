package relay

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestStatusLine(t *testing.T) {
	var b bytes.Buffer
	if err := WriteStatus(&b, nil); err != nil {
		t.Fatal(err)
	}
	b.WriteString("rest")
	if err := readStatus(&b); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(&b); err != nil || string(rest) != "rest" {
		t.Errorf("rest = %q, %v", rest, err)
	}
	if err := WriteStatus(&b, errors.New("no\nport")); err != nil {
		t.Fatal(err)
	}
	if err := readStatus(&b); err == nil || err.Error() != "no\nport" {
		t.Errorf("err = %v", err)
	}
	for _, bad := range []string{"", "x", "text\n", strings.Repeat("x", maxStatusLine+1)} {
		if err := readStatus(strings.NewReader(bad)); err == nil {
			t.Errorf("%.10q is not an answer", bad)
		}
	}
}
