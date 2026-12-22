package kubevirt

import "encoding/base64"

// KubeVirt's packaging of the Windows answer file. The answer file itself is
// backend-neutral and lives in pkg/windows (#132); what is KubeVirt-specific
// is how it reaches the guest — a Secret presented as a `cdrom` volume, which
// KubeVirt packages into a real ISO9660 image. Other backends attach an ISO
// built on the host instead. It is a Secret because the answer file holds the
// Administrator password.

// AutounattendName is the name of the object with a given Windows VM's answer
// file. Releases up to 0.7 kept the file in a ConfigMap of the same name.
func AutounattendName(vmName string) string { return vmName + "-autounattend" }

// GenerateAutounattendSecret wraps xml as the Secret KubeVirt will package
// into an ISO9660 CD-ROM. The key name matters: Windows Setup looks for a file
// literally named "autounattend.xml" at the media root.
func GenerateAutounattendSecret(vmName, ns, xml string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      AutounattendName(vmName),
			"namespace": ns,
			"labels":    map[string]any{VMLabel: vmName},
		},
		"data": map[string]any{
			"autounattend.xml": base64.StdEncoding.EncodeToString([]byte(xml)),
		},
	}
}
