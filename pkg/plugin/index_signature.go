package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

// errNoIndexSignature reports that a source publishes no signature bundle for
// its index.
var errNoIndexSignature = errors.New("the marketplace index has no signature")

// indexRecord is what Corral remembers of the last signed index it accepted
// from a source.
type indexRecord struct {
	Signer   Signer    `json:"signer"`
	SignedAt time.Time `json:"signedAt"`
}

func indexRecordsPath() string { return under(configDir(), "marketplace-signatures.json") }

// indexSignatureRetryDelay is the wait before the second attempt. A publisher
// replaces the index and its bundle one after the other, so a reader can get
// one of each for a moment.
var indexSignatureRetryDelay = 2 * time.Second

// verifiedIndex returns the index of a source with a trust anchor, starting
// from the bytes fetched already. The index decides which build is current and
// which permissions the operator is asked for, so it must be signed by the
// source's signer, and it must not be older than the last one accepted.
//
// The built-in marketplace always signs its index. A source the operator added
// with a signer may predate signed indexes: it is accepted with a warning until
// Corral has seen a signed index from it, and never without one after that.
func verifiedIndex(client *http.Client, source Source, data []byte) ([]byte, error) {
	anchor := source.TrustAnchor()
	if anchor == nil {
		return data, nil
	}
	signedAt, err := verifyIndexSignature(client, source.URL, data, *anchor)
	if err != nil && !errors.Is(err, errNoIndexSignature) {
		time.Sleep(indexSignatureRetryDelay)
		if data, err = fetchIndexBytes(client, source.URL); err != nil {
			return nil, err
		}
		signedAt, err = verifyIndexSignature(client, source.URL, data, *anchor)
	}
	records := readIndexRecords()
	last, seen := records[source.URL]
	seen = seen && last.Signer == *anchor
	if errors.Is(err, errNoIndexSignature) && source.URL != DefaultMarketplaceURL && !seen {
		fmt.Fprintf(os.Stderr, "warning: marketplace %q does not sign its index; publish %s next to it\n", source.Name, signatureBundleSuffix)
		return data, nil
	}
	if err != nil {
		return nil, fmt.Errorf("refusing the marketplace index: %w", err)
	}
	if seen && signedAt.Before(last.SignedAt) {
		return nil, fmt.Errorf("refusing the marketplace index: it was signed at %s, before the last one read (%s)",
			signedAt.UTC().Format(time.RFC3339), last.SignedAt.UTC().Format(time.RFC3339))
	}
	if !seen || signedAt.After(last.SignedAt) {
		if err := saveIndexRecord(source.URL, indexRecord{Signer: *anchor, SignedAt: signedAt}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: cannot record the signing time of marketplace %q: %v\n", source.Name, err)
		}
	}
	return data, nil
}

// indexBundleURL is the URL of the signature bundle of the index at raw: the
// same URL with the bundle suffix on its path.
func indexBundleURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	u.Path += signatureBundleSuffix
	u.RawPath = ""
	return u.String(), nil
}

var indexRecordsMu sync.Mutex

func readIndexRecords() map[string]indexRecord {
	records := map[string]indexRecord{}
	data, err := os.ReadFile(indexRecordsPath())
	if err != nil {
		return records
	}
	if err := json.Unmarshal(data, &records); err != nil {
		fmt.Fprintf(os.Stderr, "warning: ignoring %s: %v\n", indexRecordsPath(), err)
		return map[string]indexRecord{}
	}
	return records
}

func saveIndexRecord(sourceURL string, record indexRecord) error {
	indexRecordsMu.Lock()
	defer indexRecordsMu.Unlock()
	records := readIndexRecords()
	if last, ok := records[sourceURL]; ok && last.Signer == record.Signer && last.SignedAt.After(record.SignedAt) {
		return nil
	}
	records[sourceURL] = record
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(indexRecordsPath(), data, 0600)
}
