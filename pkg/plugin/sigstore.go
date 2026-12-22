//go:build !js

package plugin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/tuf"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// trustedMaterial returns the Sigstore trust roots (Fulcio CAs, Rekor and CT
// log keys). CORRAL_SIGSTORE_TRUSTED_ROOT points at a trusted_root.json for
// hosts that cannot reach the public-good TUF repository; otherwise the root
// comes from TUF, cached in the user cache directory. A variable so tests can
// substitute a virtual Sigstore.
var trustedMaterial = func() (root.TrustedMaterial, error) {
	if path := os.Getenv("CORRAL_SIGSTORE_TRUSTED_ROOT"); path != "" {
		return root.NewTrustedRootFromPath(path)
	}
	// No fallback to the shared temp directory: another local user could
	// create the cache directory there first.
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("locate the Sigstore cache directory: %w; set CORRAL_SIGSTORE_TRUSTED_ROOT to a trusted_root.json instead", err)
	}
	opts := tuf.DefaultOptions().WithCachePath(filepath.Join(cache, "corral", "sigstore-tuf"))
	return root.FetchTrustedRootWithOptions(opts)
}

// verifierOptions match the Sigstore public-good deployment: certificates
// carry an SCT, and each signature has a Rekor entry. A variable so tests can
// use a virtual Sigstore, which issues no SCTs.
var verifierOptions = []verify.VerifierOption{
	verify.WithSignedCertificateTimestamps(1),
	verify.WithTransparencyLog(1),
	verify.WithObserverTimestamps(1),
}

// loadBundle parses a Sigstore bundle. A variable so tests can hand the
// verifier entities produced by a virtual Sigstore.
var loadBundle = func(data []byte) (verify.SignedEntity, error) {
	var b bundle.Bundle
	if err := b.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return &b, nil
}

// verifierFor returns the verifier, and the policy that an artifact with the
// given SHA-256 digest is signed by signer.
func verifierFor(digest []byte, signer Signer) (*verify.Verifier, verify.PolicyBuilder, error) {
	var policy verify.PolicyBuilder
	if !signer.Valid() {
		return nil, policy, fmt.Errorf("signer identity and issuer are both required")
	}
	material, err := trustedMaterial()
	if err != nil {
		return nil, policy, fmt.Errorf("loading Sigstore trusted root (set CORRAL_SIGSTORE_TRUSTED_ROOT when offline): %w", err)
	}
	verifier, err := verify.NewVerifier(material, append([]verify.VerifierOption{verify.WithoutStatementPredicate()}, verifierOptions...)...)
	if err != nil {
		return nil, policy, err
	}
	identity, err := verify.NewShortCertificateIdentity(signer.Issuer, "", signer.Identity, "")
	if err != nil {
		return nil, policy, err
	}
	return verifier, verify.NewPolicy(verify.WithArtifactDigest("sha256", digest), verify.WithCertificateIdentity(identity)), nil
}

// signingTime is the latest verified timestamp of a signature.
func signingTime(signed *verify.VerificationResult) time.Time {
	var at time.Time
	for _, ts := range signed.VerifiedTimestamps {
		if ts.Timestamp.After(at) {
			at = ts.Timestamp
		}
	}
	return at
}

// verifyIndexSignature checks the signature bundle published next to the
// marketplace index at indexURL, and returns when signer signed it. The error
// is errNoIndexSignature when there is no bundle.
func verifyIndexSignature(client *http.Client, indexURL string, index []byte, signer Signer) (time.Time, error) {
	bundleURL, err := indexBundleURL(indexURL)
	if err != nil {
		return time.Time{}, err
	}
	sig, err := fetchBundle(client, bundleURL)
	if errors.Is(err, errBundleNotFound) {
		return time.Time{}, fmt.Errorf("%w: %w", errNoIndexSignature, err)
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("signature: %w", err)
	}
	digest := sha256.Sum256(index)
	verifier, policy, err := verifierFor(digest[:], signer)
	if err != nil {
		return time.Time{}, err
	}
	signed, err := verifier.Verify(sig, policy)
	if err != nil {
		return time.Time{}, fmt.Errorf("signature: %w", err)
	}
	return signingTime(signed), nil
}

// verifySigstore checks that the artifact with the given SHA-256 digest is
// signed by signer and carries an SPDX SBOM attested by the same signer. The
// bundles are read from artifactURL plus the sidecar suffixes.
func verifySigstore(client *http.Client, artifactURL, digestHex string, signer Signer) (signedBuild, error) {
	digest, err := hex.DecodeString(digestHex)
	if err != nil || len(digest) != 32 {
		return signedBuild{}, fmt.Errorf("invalid artifact digest %q", digestHex)
	}
	verifier, policy, err := verifierFor(digest, signer)
	if err != nil {
		return signedBuild{}, err
	}

	sig, err := fetchBundle(client, artifactURL+signatureBundleSuffix)
	if err != nil {
		return signedBuild{}, fmt.Errorf("signature: %w", err)
	}
	signed, err := verifier.Verify(sig, policy)
	if err != nil {
		return signedBuild{}, fmt.Errorf("signature: %w", err)
	}
	build := signedBuild{SignedAt: signingTime(signed)}

	att, err := fetchBundle(client, artifactURL+sbomBundleSuffix)
	if err != nil {
		return signedBuild{}, fmt.Errorf("SBOM attestation: %w", err)
	}
	// With an artifact digest in the policy, Verify also checks that the
	// in-toto subject names this artifact.
	if _, err := verifier.Verify(att, policy); err != nil {
		return signedBuild{}, fmt.Errorf("SBOM attestation: %w", err)
	}
	if build.SBOM, build.Subject, err = spdxPredicate(att, digestHex); err != nil {
		return signedBuild{}, err
	}
	return build, nil
}

// errBundleNotFound reports a bundle URL with nothing to download.
var errBundleNotFound = errors.New("no bundle")

func fetchBundle(client *http.Client, url string) (verify.SignedEntity, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusForbidden, http.StatusGone:
		// Object stores answer 403 for an object that does not exist.
		return nil, fmt.Errorf("%w: downloading %s: %s", errBundleNotFound, url, resp.Status)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	if len(data) > maxBundleBytes {
		return nil, fmt.Errorf("%s exceeds %d MiB", url, maxBundleBytes>>20)
	}
	entity, err := loadBundle(data)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", url, err)
	}
	return entity, nil
}

// spdxPredicate returns the SPDX document from a verified attestation, and
// the name the attestation gives the subject with the given SHA-256 digest.
// Both are read straight from the signed DSSE payload.
func spdxPredicate(att verify.SignedEntity, digestHex string) ([]byte, string, error) {
	content, err := att.SignatureContent()
	if err != nil {
		return nil, "", err
	}
	envelope := content.EnvelopeContent()
	if envelope == nil {
		return nil, "", fmt.Errorf("SBOM attestation is not an in-toto attestation")
	}
	payload, err := envelope.RawEnvelope().DecodeB64Payload()
	if err != nil {
		return nil, "", fmt.Errorf("SBOM attestation payload: %w", err)
	}
	var stmt struct {
		Subject []struct {
			Name   string            `json:"name"`
			Digest map[string]string `json:"digest"`
		} `json:"subject"`
		PredicateType string          `json:"predicateType"`
		Predicate     json.RawMessage `json:"predicate"`
	}
	if err := json.Unmarshal(payload, &stmt); err != nil {
		return nil, "", fmt.Errorf("SBOM attestation statement: %w", err)
	}
	if stmt.PredicateType != spdxPredicateType {
		return nil, "", fmt.Errorf("SBOM attestation has predicate type %q, want %q", stmt.PredicateType, spdxPredicateType)
	}
	predicate := bytes.TrimSpace(stmt.Predicate)
	if len(predicate) == 0 || predicate[0] != '{' {
		return nil, "", fmt.Errorf("SBOM attestation carries no SPDX document")
	}
	for _, subject := range stmt.Subject {
		if strings.EqualFold(subject.Digest["sha256"], digestHex) {
			return predicate, subject.Name, nil
		}
	}
	return nil, "", fmt.Errorf("SBOM attestation names no subject with this artifact's digest")
}
