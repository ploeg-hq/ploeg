package provider

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

func TestUnreachableNamesTheHostAndTheCauseAndNeverTheRestOfTheURL(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{&net.OpError{Op: "dial", Err: &net.DNSError{Name: "git.example.com", Server: "10.96.0.10:53", IsNotFound: true}}, "git.example.com has no address in DNS"},
		{&net.DNSError{Name: "git.example.com", IsTimeout: true}, "DNS gave no answer for git.example.com"},
		{x509.UnknownAuthorityError{}, "the certificate of git.example.com comes from an authority Ploeg does not trust"},
		{x509.CertificateInvalidError{Reason: x509.Expired}, "the certificate of git.example.com has expired or is not valid yet"},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "git.example.com refused the connection"},
		{context.DeadlineExceeded, "git.example.com did not answer in time, which a firewall or NetworkPolicy can cause"},
		{errors.New("unexpected EOF"), "git.example.com gave no answer (unexpected EOF)"},
	} {
		err := Unreachable(&url.Error{Op: "Get", URL: "https://git.example.com/api?token=SECRET", Err: tc.cause})
		var unreachable *UnreachableError
		if !errors.As(err, &unreachable) || unreachable.Reason != tc.want {
			t.Errorf("reason = %v, want %q", err, tc.want)
		}
		if !errors.Is(err, ErrVendorUnavailable) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("error = %v", err)
		}
	}
}

func TestUnreachableRecognisesACertificateTheClientDoesNotTrust(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	_, err := http.Get(srv.URL)
	if got := Unreachable(err).Error(); !strings.HasSuffix(got, "comes from an authority Ploeg does not trust") {
		t.Errorf("reason = %q", got)
	}
}
