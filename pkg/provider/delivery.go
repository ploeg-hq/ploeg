package provider

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// DeliveryIdentifier is implemented by a TrackerProvider or ForgeProvider
// whose webhooks can be told apart by an id that stays the same when the
// sender redelivers. Ploeg claims a delivery under that id before it acts and
// marks it complete only after every effect committed, so a redelivery of a
// completed delivery does nothing and a delivery that failed or crashed part
// way acts again. ploegd calls DeliveryID after ParseWebhook accepted the
// request.
type DeliveryIdentifier interface {
	DeliveryID(r *http.Request) string
}

// SyntheticDeliveryID derives a delivery id from fields of a signed payload,
// for a sender that puts no delivery id on its webhooks. The fields name the
// provider, the event kind, the object and when the object changed. It
// returns "" when any field is empty, because an id built without the change
// time would treat two real changes as one delivery and drop the second.
func SyntheticDeliveryID(fields ...string) string {
	for _, f := range fields {
		if strings.TrimSpace(f) == "" {
			return ""
		}
	}
	h := sha256.New()
	for _, f := range fields {
		fmt.Fprintf(h, "%d:%s", len(f), f)
	}
	return "synthetic:" + hex.EncodeToString(h.Sum(nil))
}

// ErrPayloadTooLarge is returned for a webhook delivery over its provider's
// limit. Nothing of such a delivery is acted on, its signature included.
var ErrPayloadTooLarge = errors.New("webhook payload too large")

// ReadWebhookBody reads a request body of at most limit bytes and puts it
// back, so ParseWebhook and DeliveryID can both read the same payload. A
// larger body is ErrPayloadTooLarge.
func ReadWebhookBody(r *http.Request, limit int64) ([]byte, error) {
	if r.ContentLength > limit {
		return nil, fmt.Errorf("%w: %d bytes, more than %d", ErrPayloadTooLarge, r.ContentLength, limit)
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%w: more than %d bytes", ErrPayloadTooLarge, limit)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}
