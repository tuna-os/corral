package vmtest

import "testing"

// Parse reads a YAML file from the project under test. A malformed spec must
// be an error, never a panic, and a spec that parses must get through the
// WithDefaults step that follows it with the values a run cannot do without.
//
// Run longer with: go test -run xxx -fuzz FuzzParseSpec ./pkg/vmtest/
func FuzzParseSpec(f *testing.F) {
	for _, seed := range []string{
		"",
		"{}",
		"null",
		"[]",
		"bootc: quay.io/fedora/fedora-bootc:41\ncpus: 4\nmemory: 4GiB\ndisk: 20G\ntimeout: 15m\n",
		"timeout: 90\nscreenshots:\n  interval: -1s\n  video: true\n  requirePaint: true\n",
		"timeout: soon\n",
		"timeout: [1, 2]\n",
		"cpus: -1\nmemory: \"0\"\ndisk: B\n",
		"memory: 4KMGT\ndisk: \" \"\n",
		"users:\n  - name: tester\n    password: secret\n    sudo: true\n    groups: [wheel]\n",
		"files:\n  - path: /etc/motd\n    content: |\n      hello\n    mode: \"0644\"\n",
		"provision:\n  - mode: image\n    script: dnf -y install jq\nchecks: [\"true\"]\n",
		"guestAssertions:\n  id: fedora\n  desktop:\n    sessionCommand: gnome-session\n",
		"guestAssertions: null\nkargs:\n  - quiet\n",
		"package: [jq]\n",
		"name: &a x\nsshUser: *a\n",
		"users: &a [*a]\n",
		"<<: {name: merged}\n",
		"name: !!binary aGk=\n",
		"\x00",
		"a: b: c",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		spec, err := Parse(data)
		if err != nil {
			return
		}
		spec.WithDefaults()
		if spec.Name == "" || spec.CPUs <= 0 || spec.Memory == "" || spec.Disk == "" ||
			spec.Timeout <= 0 || spec.SSHUser == "" || spec.Artifacts == "" ||
			spec.Screenshots.Interval == 0 || spec.LayerEngine == "" {
			t.Errorf("Parse(%q) then WithDefaults left a default unset: %+v", data, spec)
		}
	})
}
