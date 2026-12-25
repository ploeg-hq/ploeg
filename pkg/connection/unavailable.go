package connection

import (
	"errors"

	"github.com/ploeg-hq/ploeg/pkg/provider"
)

// vendorUnavailable refuses a request because the vendor gave no usable
// answer. what says what could not be done, without a full stop. The log has
// the whole error; the message only the reason a request got no answer.
func (s *Service) vendorUnavailable(what, kind, instance string, err error) *Error {
	s.log().Warn("connection vendor unavailable", "kind", kind, "instance", instance, "err", err)
	return refuse(503, "vendor_unavailable", what+reasonSuffix(err)+".")
}

// probeUnavailable is vendorUnavailable for a probe that ended Unknown, which
// the probe itself has logged.
func probeUnavailable(what string, report ProbeReport) *Error {
	return &Error{Status: 503, Code: "vendor_unavailable", Message: what + reasonSuffix(report.unavailable) + ".", Checks: report.Checks}
}

func reasonSuffix(err error) string {
	var unreachable *provider.UnreachableError
	if errors.As(err, &unreachable) {
		return ": " + unreachable.Reason
	}
	return ""
}
