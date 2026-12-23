package ct

import (
	"bytes"
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// stripJSONComments scans a devcontainer.json by hand, and the file comes from
// the project, not from the user. An input cut short in a string or a comment
// must not panic. Valid JSON has no comment and no trailing comma, so it must
// come back unchanged: a changed byte there is a changed setting.
//
// Run longer with: go test -run xxx -fuzz FuzzStripJSONComments ./pkg/ct/
func FuzzStripJSONComments(f *testing.F) {
	for _, src := range []string{
		"",
		`{"image": "fedora:41", "forwardPorts": [3000, "8080:80"], "x": null}`,
		`{"a": ", }", "b": "[1, ]"}`,
		`{"a": "https://example.com", "b": "/* no comment */"}`,
		`{"a": "\", }", "b": "\\", "c": "\\\"//"}`,
		"{\n  // line\n  \"a\": 1 /* block */\n}",
		`{"a": [1, 2, ], }`,
		"{\"a\": 1, // last\n}",
		`[1, /* last */ ]`,
		`{"a": "unterminated, }`,
		`{"a": "\`,
		`{"a": 1 /* unterminated`,
		"/",
		"{} /*",
		"{} /**",
		"{} //",
	} {
		f.Add([]byte(src))
	}

	f.Fuzz(func(t *testing.T, src []byte) {
		valid := json.Valid(src)
		in := bytes.Clone(src)
		out := stripJSONComments(src)
		if valid && !bytes.Equal(out, in) {
			t.Errorf("stripJSONComments changed valid JSON %q to %q", in, out)
		}
	})
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// parseMount reads a mount string from the project's devcontainer.json. A
// malformed string must be an error, never a panic. A parse that succeeds must
// give a volume name Kubernetes accepts, and the same one each time: a second
// `ct create` finds the PVC by that name.
//
// Run longer with: go test -run xxx -fuzz FuzzParseMount ./pkg/ct/
func FuzzParseMount(f *testing.F) {
	for _, s := range []string{
		"",
		"source=/host/path,target=/container/path,type=bind",
		"source=cache,target=/cache,type=volume",
		"source=cache,target=/cache",
		"target=/cache,type=volume",
		"source=cache,type=volume",
		"source=cache,target=/cache,type=tmpfs",
		"source=/,target=/host,type=bind",
		"source=.,target=/w",
		"source=a_b,target=/w",
		"source=A.B,target=/w",
		"source=-a,target=/w",
		"source=a-,target=/w",
		"source=" + strings.Repeat("a", 57) + ",target=/w",
		"source=" + strings.Repeat("a", 58) + ",target=/w",
		"source=" + strings.Repeat("a-", 100) + ",target=/w",
		"source=données,target=/w",
		"source=\xff\xfe,target=/w",
		"source=a,source=b,target=/x,target=/y,type=bind,type=volume",
		"readonly,source=cache,target=/cache,consistency",
		" source = cache , target = /cache ",
	} {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, s string) {
		m, err := parseMount(s)
		if err != nil {
			return
		}
		if m == nil {
			t.Fatalf("parseMount(%q) returned no mount and no error", s)
		}
		if m.MountPath == "" {
			t.Errorf("parseMount(%q) has no MountPath", s)
		}
		if !strings.HasPrefix(m.Name, "mount-") || len(m.Name) > maxNameLen || !dnsLabel.MatchString(m.Name) {
			t.Errorf("parseMount(%q).Name = %q, want a DNS label that starts with mount-", s, m.Name)
		}
		if (m.HostPath == "") == (m.PVCName == "") {
			t.Errorf("parseMount(%q) = %+v, want exactly one of HostPath and PVCName", s, m)
		}
		if m.PVCName != "" && m.PVCName != m.Name {
			t.Errorf("parseMount(%q).PVCName = %q, want the volume name %q", s, m.PVCName, m.Name)
		}
		again, err := parseMount(s)
		if err != nil {
			t.Fatalf("parseMount(%q) failed the second time: %v", s, err)
		}
		if !reflect.DeepEqual(again, m) {
			t.Errorf("parseMount(%q) twice: got %+v, then %+v", s, m, again)
		}
	})
}
