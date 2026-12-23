package sdk

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// ParseDocument reads what a plugin printed, which corral does not control.
// It must refuse a bad document rather than panic, and must never return one
// over the limits the web UI relies on. A document it accepts must also
// survive MarshalJSON, which is how corral passes it on.
//
// Run longer with: go test -run xxx -fuzz FuzzParseDocument ./pkg/plugin/sdk/
func FuzzParseDocument(f *testing.F) {
	for _, seed := range []string{
		"",
		"null",
		"{}",
		`{"kind":"rows","rows":[{"label":"This month","value":"$41.20","state":"ok"}]}`,
		`{"kind":"rows"}`,
		`{"kind":"rows","rows":null}`,
		`{"kind":"rows","rows":[null]}`,
		`{"kind":"rows","rows":[{"label":"a","value":"b","state":"purple"}]}`,
		`{"kind":"table","columns":["Host","State"],"rows":[["i-0abc","stopped"]]}`,
		`{"kind":"table","columns":["Host"],"rows":[["a","b"]]}`,
		`{"kind":"table","columns":["Host"],"rows":[null]}`,
		`{"kind":"table","columns":[]}`,
		`{"kind":"message","text":"No instances carry the corral tag."}`,
		`{"kind":"message","text":"<b>\u0000\ud800</b>"}`,
		"{\"kind\":\"message\",\"text\":\"\xff\"}",
		`{"kind":"message","text":" "}`,
		`{"kind":"message","text":"a","cells":[]}`,
		`{"kind":"message","text":"a"} {}`,
		`{"kind":"chart"}`,
		`{"kind":"message","text":"` + strings.Repeat("é", MaxDocumentText) + `"}`,
		`{"kind":"message","text":"` + strings.Repeat("é", MaxDocumentText+1) + `"}`,
		`{"kind":"rows","rows":[{}` + strings.Repeat(",{}", MaxDocumentRows) + `]}`,
		`{"kind":"table","columns":[""` + strings.Repeat(`,""`, MaxDocumentCols) + `]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		doc, err := ParseDocument(raw)
		if err != nil {
			return
		}
		checkDocumentLimits(t, raw, doc)

		encoded, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("ParseDocument(%q) = %+v, which does not marshal: %v", raw, doc, err)
		}
		if len(encoded) > MaxDocumentBytes {
			// encoding/json writes "<" as "\u003c", so a document just under
			// the byte limit can encode to one over it.
			return
		}
		round, err := ParseDocument(encoded)
		if err != nil {
			t.Fatalf("ParseDocument(%q) marshals to %q, which does not re-parse: %v", raw, encoded, err)
		}
		if !reflect.DeepEqual(round, doc) {
			t.Errorf("ParseDocument(%q) round trip: got %+v, want %+v", raw, round, doc)
		}
	})
}

// checkDocumentLimits fails the test when an accepted document is over a Max*
// limit.
func checkDocumentLimits(t *testing.T, raw []byte, doc Document) {
	t.Helper()
	if len(raw) > MaxDocumentBytes {
		t.Errorf("ParseDocument accepted %d bytes; the limit is %d", len(raw), MaxDocumentBytes)
	}
	if len(doc.Rows) > MaxDocumentRows || len(doc.Cells) > MaxDocumentRows {
		t.Errorf("ParseDocument(%q) returned %d rows and %d table rows; the limit is %d",
			raw, len(doc.Rows), len(doc.Cells), MaxDocumentRows)
	}
	if len(doc.Columns) > MaxDocumentCols {
		t.Errorf("ParseDocument(%q) returned %d columns; the limit is %d", raw, len(doc.Columns), MaxDocumentCols)
	}
	if n := utf8.RuneCountInString(doc.Text); n > MaxDocumentText {
		t.Errorf("ParseDocument(%q) returned a text of %d characters; the limit is %d", raw, n, MaxDocumentText)
	}
	short := append([]string{}, doc.Columns...)
	for _, r := range doc.Rows {
		short = append(short, r.Label, r.Value)
	}
	for _, cells := range doc.Cells {
		if len(cells) != len(doc.Columns) {
			t.Errorf("ParseDocument(%q) returned a row of %d cells for %d columns", raw, len(cells), len(doc.Columns))
		}
		short = append(short, cells...)
	}
	for _, s := range short {
		if n := utf8.RuneCountInString(s); n > MaxDocumentString {
			t.Errorf("ParseDocument(%q) returned a string of %d characters; the limit is %d", raw, n, MaxDocumentString)
		}
	}
}
