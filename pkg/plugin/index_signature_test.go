//go:build !js

package plugin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// indexHost serves a marketplace index and its bundle, signed by a virtual
// Sigstore. An empty bundle answers 404.
type indexHost struct {
	t        *testing.T
	vs       *ca.VirtualSigstore
	index    []byte
	bundle   string
	entities map[string]verify.SignedEntity
	requests []string
	onServe  func(path string)
	url      string
}

func newIndexHost(t *testing.T) *indexHost {
	t.Helper()
	isolateSources(t)
	vs, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	h := &indexHost{t: t, vs: vs, entities: map[string]verify.SignedEntity{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.requests = append(h.requests, r.URL.Path)
		if h.onServe != nil {
			h.onServe(r.URL.Path)
		}
		switch r.URL.Path {
		case "/marketplace-index.json":
			_, _ = w.Write(h.index)
		case "/marketplace-index.json" + signatureBundleSuffix:
			if h.bundle == "" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(h.bundle))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL + "/marketplace-index.json"

	oldMaterial, oldOptions, oldLoad, oldDelay := trustedMaterial, verifierOptions, loadBundle, indexSignatureRetryDelay
	trustedMaterial = func() (root.TrustedMaterial, error) { return vs, nil }
	verifierOptions = []verify.VerifierOption{verify.WithTransparencyLog(1), verify.WithObserverTimestamps(1)}
	loadBundle = func(data []byte) (verify.SignedEntity, error) {
		if e, ok := h.entities[string(data)]; ok {
			return e, nil
		}
		return nil, os.ErrInvalid
	}
	indexSignatureRetryDelay = 0
	t.Cleanup(func() {
		trustedMaterial, verifierOptions, loadBundle, indexSignatureRetryDelay = oldMaterial, oldOptions, oldLoad, oldDelay
	})
	return h
}

func indexNamed(plugin string) []byte {
	return []byte(v2Index(plugin, "https://example.com/corral-"+plugin, strings.Repeat("a", 64)))
}

// sign publishes a bundle over index, signed by identity at the given time.
func (h *indexHost) sign(identity string, index []byte, at time.Time) {
	h.t.Helper()
	e, err := h.vs.SignAtTime(identity, testIssuer, index, at)
	if err != nil {
		h.t.Fatal(err)
	}
	h.bundle = "bundle-" + at.String() + identity
	h.entities[h.bundle] = e
}

func (h *indexHost) source() Source {
	return Source{Name: "acme", URL: h.url, Enabled: true, Signer: &testSigner}
}

func TestFetchSource_SignedIndex(t *testing.T) {
	now := time.Now()
	const refused = "refusing the marketplace index"
	cases := []struct {
		name string
		run  func(h *indexHost) error
		want string // "" means accepted
	}{
		{"signed by the source's signer", func(h *indexHost) error {
			h.sign(testIdentity, h.index, now.Add(time.Minute))
			_, err := fetchSource(h.source())
			return err
		}, ""},
		{"changed after it was signed", func(h *indexHost) error {
			h.sign(testIdentity, h.index, now.Add(time.Minute))
			h.index = indexNamed("other")
			_, err := fetchSource(h.source())
			return err
		}, refused},
		{"signed by another identity", func(h *indexHost) error {
			h.sign("https://github.com/other/fork/.github/workflows/release.yml@refs/heads/main", h.index, now.Add(time.Minute))
			_, err := fetchSource(h.source())
			return err
		}, refused},
		{"a source that has not signed yet", func(h *indexHost) error {
			_, err := fetchSource(h.source())
			return err
		}, ""},
		{"a source that stops signing", func(h *indexHost) error {
			h.sign(testIdentity, h.index, now.Add(time.Minute))
			if _, err := fetchSource(h.source()); err != nil {
				h.t.Fatal(err)
			}
			h.bundle = ""
			_, err := fetchSource(h.source())
			return err
		}, refused},
		{"an index older than the last one", func(h *indexHost) error {
			h.sign(testIdentity, h.index, now.Add(8*time.Minute))
			if _, err := fetchSource(h.source()); err != nil {
				h.t.Fatal(err)
			}
			h.index = indexNamed("older")
			h.sign(testIdentity, h.index, now.Add(2*time.Minute))
			_, err := fetchSource(h.source())
			return err
		}, "before the last one read"},
		{"a newer index", func(h *indexHost) error {
			h.sign(testIdentity, h.index, now.Add(2*time.Minute))
			if _, err := fetchSource(h.source()); err != nil {
				h.t.Fatal(err)
			}
			h.index = indexNamed("newer")
			h.sign(testIdentity, h.index, now.Add(8*time.Minute))
			_, err := fetchSource(h.source())
			return err
		}, ""},
		{"replaced while it is read", func(h *indexHost) error {
			// The first read gets the old index and the new bundle.
			newIndex := indexNamed("newer")
			h.sign(testIdentity, newIndex, now.Add(time.Minute))
			h.onServe = func(path string) {
				if strings.HasSuffix(path, signatureBundleSuffix) {
					h.index = newIndex
				}
			}
			idx, err := fetchSource(h.source())
			if err == nil && idx.Find("newer") == nil {
				h.t.Error("the second read's index was not the one used")
			}
			return err
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newIndexHost(t)
			h.index = indexNamed("demo")
			err := tc.run(h)
			if tc.want == "" && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want one with %q", err, tc.want)
			}
		})
	}
}

// A source without a trust anchor has nothing to verify against, and its host
// is not asked for a bundle.
func TestFetchSource_NoAnchorAsksForNoBundle(t *testing.T) {
	h := newIndexHost(t)
	h.index = indexNamed("demo")
	if _, err := fetchSource(Source{Name: "plain", URL: h.url, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if len(h.requests) != 1 {
		t.Errorf("requests = %v, want the index only", h.requests)
	}
}

type hostRewrite struct{ to string }

func (rt hostRewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(rt.to, "http://")
	r.URL.Path = r.URL.Path[strings.LastIndex(r.URL.Path, "/"):]
	return http.DefaultTransport.RoundTrip(r)
}

// The built-in marketplace has no grace period: its index is always signed.
func TestVerifiedIndex_BuiltInMarketplaceMustBeSigned(t *testing.T) {
	h := newIndexHost(t)
	h.index = indexNamed("demo")
	client := &http.Client{Transport: hostRewrite{strings.TrimSuffix(h.url, "/marketplace-index.json")}}
	builtIn := Source{Name: "corral", URL: DefaultMarketplaceURL, Enabled: true}

	if _, err := verifiedIndex(client, builtIn, h.index); err == nil || !strings.Contains(err.Error(), errNoIndexSignature.Error()) {
		t.Fatalf("unsigned built-in index: err = %v, want %v", err, errNoIndexSignature)
	}
	h.sign(FirstPartySigner.Identity, h.index, time.Now().Add(time.Minute))
	if got, err := verifiedIndex(client, builtIn, h.index); err != nil || !bytes.Equal(got, h.index) {
		t.Fatalf("signed built-in index: %v", err)
	}
}

func TestIndexBundleURL(t *testing.T) {
	for in, want := range map[string]string{
		DefaultMarketplaceURL:                 DefaultMarketplaceURL + ".sigstore.json",
		"https://p.example/a/index.json?v=2":  "https://p.example/a/index.json.sigstore.json?v=2",
		"https://p.example/a%20b/index.json#": "https://p.example/a%20b/index.json.sigstore.json",
	} {
		if got, err := indexBundleURL(in); err != nil || got != want {
			t.Errorf("indexBundleURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}
