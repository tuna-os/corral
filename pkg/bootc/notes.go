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

// sharedFolderCheck is sh for a desktop that is built. Without spice-webdavd the
// guest cannot open what Corral shares with it (pkg/davshare), and not every
// distribution has the package: AlmaLinux 10 does not, nor EPEL 10.
const sharedFolderCheck = `if ! PATH="$PATH:/usr/sbin" command -v spice-webdavd >/dev/null 2>&1; then
  echo "` + buildNote + `this image has no spice-webdavd, so a shared folder and a printer do not work in this desktop"
fi
`
