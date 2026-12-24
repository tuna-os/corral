package catalog

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

// BootcImage is a bootc (bootable container) image that the bootc plugin can
// build into a VM disk: a base image of a distro, or a listing of
// https://bootables.org that passed that catalog's check of the image and its
// signature.
type BootcImage struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Image       string `json:"image"`  // OCI ref
	Source      string `json:"source"` // the distro's site, or the repository the image is built from
	Publisher   string `json:"publisher,omitempty"`
	Logo        string `json:"logo"`              // simple-icons slug for the wizard card
	Desktop     string `json:"desktop,omitempty"` // display name such as "KDE Plasma"; "" for none
	Base        string `json:"base,omitempty"`    // what it is built on, such as "Fedora 44"
	// Architectures that the image had at its last check, of amd64 and arm64.
	Architectures []string `json:"architectures,omitempty"`
	Experimental  bool     `json:"experimental,omitempty"` // its publisher says it is not for daily use
	Stale         bool     `json:"stale,omitempty"`        // its publisher has not built it for months
	// MadeFor names hardware that a VM does not have, such as "NVIDIA GPUs".
	MadeFor string `json:"madeFor,omitempty"`
	Page    string `json:"page,omitempty"` // about the image, on bootables.org
	// Signer is who signs the image according to its listing. Corral only
	// carries it: nothing checks the signature when an image is pulled.
	Signer BootcSigner `json:"signer,omitzero"`
}

// BootcSigner is how to check an image with cosign: a keyless signature by the
// workflows that Identity (a regular expression) matches, or a public key.
type BootcSigner struct {
	Issuer    string `json:"issuer,omitempty"`
	Identity  string `json:"identity,omitempty"`
	Key       string `json:"key,omitempty"`       // URL
	KeySHA256 string `json:"keySha256,omitempty"` // the key file's digest when it was listed
}

// BootcOldName is a name that an earlier catalog had. It is not listed, and it
// still resolves.
type BootcOldName struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	Note  string `json:"note"` // why it is not listed
}

// bootcBases are the upstream distro bootc bases (hand-maintained; stable refs).
var bootcBases = []BootcImage{
	fedoraBootc("fedora-bootc", "42"),
	fedoraBootc("fedora-bootc-43", "43"),
	fedoraBootc("fedora-bootc-44", "44"),
	centosBootc("centos-bootc-stream9", "9"),
	centosBootc("centos-bootc-stream10", "10"),
}

func fedoraBootc(name, version string) BootcImage {
	return BootcImage{
		Name: name, Description: "Fedora bootc " + version + " — official Fedora bootable container base",
		Image:  "quay.io/fedora/fedora-bootc:" + version,
		Source: "fedoraproject.org", Publisher: "Fedora", Logo: "fedora", Base: "Fedora " + version,
	}
}

func centosBootc(name, version string) BootcImage {
	return BootcImage{
		Name: name, Description: "CentOS Stream " + version + " bootc — official CentOS bootable container base",
		Image:  "quay.io/centos-bootc/centos-bootc:stream" + version,
		Source: "centos.org", Publisher: "CentOS", Logo: "centos", Base: "CentOS Stream " + version,
	}
}

// BootcImages is the full bootc catalog: the distro bases, then the listings of
// bootables.org from catalog_generated.go. Those are sorted by how well they
// suit a VM: experimental images come after the rest, and images made for other
// hardware, for arm64 only or without recent builds come last. Regenerate with
// `just regen-catalog`.
var BootcImages = append(append([]BootcImage{}, bootcBases...), generatedBootcImages...)

// BootcOldNames are the names of earlier catalogs that still resolve.
var BootcOldNames = generatedBootcOldNames

// FindBootc returns the bootc catalog image with the given name, or nil. A name
// of an earlier catalog gives an image that has only a name, a reference, and a
// description that says why it is not listed.
func FindBootc(name string) *BootcImage {
	for i := range BootcImages {
		if BootcImages[i].Name == name {
			return &BootcImages[i]
		}
	}
	for _, old := range BootcOldNames {
		if old.Name == name {
			return &BootcImage{Name: old.Name, Image: old.Image, Description: old.Note}
		}
	}
	return nil
}

// ResolveBootc maps a bootc catalog name to its OCI ref; anything that isn't
// a catalog name (already an image ref) passes through unchanged.
func ResolveBootc(nameOrRef string) string {
	if b := FindBootc(nameOrRef); b != nil {
		return b.Image
	}
	return nameOrRef
}

// BootcNotice says what a person should know before a VM is built from the
// catalog name, or "" when there is nothing to say.
func BootcNotice(name string) string {
	for _, old := range BootcOldNames {
		if old.Name == name {
			return fmt.Sprintf("%q is a name of an earlier catalog (%s) and stands for %s", name, old.Note, old.Image)
		}
	}
	if b := FindBootc(name); b != nil && b.MadeFor != "" {
		return fmt.Sprintf("%q is made for %s, which a VM does not have", name, b.MadeFor)
	}
	return ""
}

// Notes are the short marks that a list shows next to an image.
func (b *BootcImage) Notes() []string {
	var notes []string
	if b.Experimental {
		notes = append(notes, "experimental")
	}
	if b.MadeFor != "" {
		notes = append(notes, "for "+b.MadeFor)
	}
	if b.Stale {
		notes = append(notes, "no recent build")
	}
	return notes
}

// SearchBootc returns the images that contain term in a field that a list
// shows, with the given desktop. Case does not matter, "" matches all, and the
// desktop "none" matches images without one.
func SearchBootc(term, desktop string) []BootcImage {
	term, desktop = strings.ToLower(term), strings.ToLower(desktop)
	var out []BootcImage
	for _, b := range BootcImages {
		switch {
		case desktop == "none" && b.Desktop != "",
			desktop != "" && desktop != "none" && !strings.Contains(strings.ToLower(b.Desktop), desktop):
			continue
		}
		text := strings.Join([]string{b.Name, b.Description, b.Source, b.Publisher, b.Desktop, b.Base}, "\n")
		if strings.Contains(strings.ToLower(text), term) {
			out = append(out, b)
		}
	}
	return out
}

// WriteBootcTable prints the images as a table that ends in their description,
// or in their reference with withRef.
func WriteBootcTable(w io.Writer, images []BootcImage, withRef bool) error {
	last := "DESCRIPTION"
	if withRef {
		last = "IMAGE"
	}
	lines := []string{"NAME\tDESKTOP\tBASE\tARCH\tNOTES\t" + last}
	for _, b := range images {
		end := b.Description
		if withRef {
			end = b.Image
		}
		lines = append(lines, strings.Join([]string{b.Name, dash(b.Desktop), dash(b.Base),
			dash(strings.Join(b.Architectures, ",")), dash(strings.Join(b.Notes(), ", ")), end}, "\t"))
	}
	return writeTable(w, lines)
}

// WriteBootcOldNames prints the names of earlier catalogs.
func WriteBootcOldNames(w io.Writer) error {
	lines := []string{"OLD NAME\tIMAGE\tWHY IT IS NOT LISTED"}
	for _, old := range BootcOldNames {
		lines = append(lines, old.Name+"\t"+old.Image+"\t"+old.Note)
	}
	return writeTable(w, lines)
}

// writeTable aligns the columns, which a tab separates.
func writeTable(w io.Writer, lines []string) error {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := io.WriteString(table, strings.Join(lines, "\n")+"\n"); err != nil {
		return err
	}
	return table.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
