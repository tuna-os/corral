package bootc

import "strings"

// buildNote starts a line of a provisioning script that the person who builds
// the image should read. The output of a script that succeeds is otherwise not
// shown. The cluster builder (pkg/kubevirt/bootc.go) looks for the same word.
const buildNote = "CORRAL_BUILD_NOTE "

// reportNotes reports the notes in the output of a provisioning script.
func reportNotes(out []byte, report func(string)) {
	for _, line := range strings.Split(string(out), "\n") {
		if note, ok := strings.CutPrefix(line, buildNote); ok {
			report(strings.TrimSpace(note))
		}
	}
}
