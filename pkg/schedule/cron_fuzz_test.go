package schedule

import (
	"reflect"
	"testing"
	"time"
)

// ParseCron reads an expression a user typed, or one stored in a schedule. A
// malformed expression must be an error, never a panic. A parse that succeeds
// must survive the string form: that is what a schedule stores, so a change of
// meaning there would make it fire at other times after a reload.
//
// Run longer with: go test -run xxx -fuzz FuzzParseCron ./pkg/schedule/
func FuzzParseCron(f *testing.F) {
	for _, expr := range []string{
		"",
		"* * * * *",
		"0 9 * * 1-5",
		"*/15 0-12/3 1,15 * *",
		"0 0 1 * 1",
		"59 23 31 12 6",
		" 0\t9  * * 1 ",
		"+5 * * * *",
		"60 * * * *",
		"5-1 * * * *",
		"5/2 * * * *",
		"*/0 * * * *",
		", * * * *",
		"@daily",
		"0 0 L * *",
		"* * * *",
		"*/9223372036854775807 * * * *",
		"*/99999999999999999999 * * * *",
	} {
		f.Add(expr, int64(1767225600)) // 2026-01-01T00:00:00Z
	}
	f.Add("* * * * *", int64(-1))
	f.Add("* * 29 2 *", int64(-1<<63))
	f.Add("* * 29 2 *", int64(1<<63-1))

	f.Fuzz(func(t *testing.T, expr string, unix int64) {
		c, err := ParseCron(expr)
		if err != nil {
			return
		}
		c.Matches(time.Unix(unix, 0).UTC())

		round, err := ParseCron(c.String())
		if err != nil {
			t.Fatalf("ParseCron(%q).String() = %q, which does not re-parse: %v", expr, c.String(), err)
		}
		if !reflect.DeepEqual(round, c) {
			t.Errorf("ParseCron(%q) round trip: got %+v, want %+v", expr, round, c)
		}
	})
}
