package plugin

import "slices"

// knownSource is a marketplace that Corral knows and does not read until the
// operator adds it. The address and the signer are compiled in, so that adding
// it takes only a name and nobody copies a signer by hand.
type knownSource struct {
	Source
	plugins []string
}

var knownSources = []knownSource{{
	Source: Source{
		Name: "tuna-os",
		URL:  "https://github.com/tuna-os/bootc-vdi/releases/latest/download/marketplace-index.json",
		Signer: &Signer{
			Identity: "https://github.com/tuna-os/bootc-vdi/.github/workflows/release.yml@refs/heads/main",
			Issuer:   "https://token.actions.githubusercontent.com",
		},
	},
	plugins: []string{"bootc-vdi"},
}}

// KnownSource returns the marketplace that Corral knows by this name.
func KnownSource(name string) (Source, bool) {
	for _, k := range knownSources {
		if k.Name == name {
			signer := *k.Signer
			source := k.Source
			source.Signer = &signer
			return source, true
		}
	}
	return Source{}, false
}

// KnownSourceOf names the marketplace that Corral knows to publish a plugin,
// or "" when there is none or the operator already has a source of that name.
func KnownSourceOf(pluginName string) string {
	for _, k := range knownSources {
		if slices.Contains(k.plugins, pluginName) &&
			!slices.ContainsFunc(Sources(), func(s Source) bool { return s.Name == k.Name }) {
			return k.Name
		}
	}
	return ""
}
