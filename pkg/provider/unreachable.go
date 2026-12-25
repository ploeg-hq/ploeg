package provider

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"syscall"
)

// UnreachableError is ErrVendorUnavailable for a request that got no answer.
// Reason names the vendor's host and the cause in words an administrator can
// act on. It never repeats the rest of the URL, which can hold a credential.
type UnreachableError struct {
	Reason string
}

func (e *UnreachableError) Error() string { return "vendor unreachable: " + e.Reason }

func (e *UnreachableError) Unwrap() error { return ErrVendorUnavailable }

// Unreachable explains the error of an HTTP client that got no answer.
func Unreachable(err error) error {
	host := "the vendor"
	var sent *url.Error
	if errors.As(err, &sent) {
		if u, parseErr := url.Parse(sent.URL); parseErr == nil && u.Host != "" {
			host = u.Host
		}
		err = sent.Err
	}
	return &UnreachableError{Reason: unreachableReason(host, err)}
}

func unreachableReason(host string, err error) string {
	var (
		name      *net.DNSError
		authority x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		network   net.Error
	)
	switch {
	case errors.As(err, &name) && name.IsNotFound:
		return host + " has no address in DNS"
	case errors.As(err, &name):
		return "DNS gave no answer for " + host
	case errors.As(err, &authority):
		return "the certificate of " + host + " comes from an authority Ploeg does not trust"
	case errors.As(err, &hostname):
		return "the certificate of " + host + " is for another name"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "the certificate of " + host + " has expired or is not valid yet"
	case errors.Is(err, syscall.ECONNREFUSED):
		return host + " refused the connection"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return host + " did not answer in time, which a firewall or NetworkPolicy can cause"
	}
	return host + " gave no answer (" + err.Error() + ")"
}
