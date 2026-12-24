package forgebroker

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

type statusError struct {
	api, method, path string
	status            int
	reason            string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s token API: %s %s: HTTP %d: %s", e.api, e.method, e.path, e.status, e.reason)
}

// MintFailure says why a Mint failed in words fit for a Run's report, or
// returns "" when err names no cause it knows. It never repeats what the
// forge wrote: people and agents read the report, and the forge's own words
// belong in ploegd's log.
func MintFailure(err error) string {
	var refused *statusError
	if errors.As(err, &refused) {
		if refused.status == http.StatusUnauthorized || refused.status == http.StatusForbidden {
			return fmt.Sprintf("the forge refused the account ploegd mints with (HTTP %d)", refused.status)
		}
		return fmt.Sprintf("the forge answered HTTP %d", refused.status)
	}
	var unreachable *url.Error
	if errors.As(err, &unreachable) {
		return "the forge did not answer"
	}
	return ""
}
