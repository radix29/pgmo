// Package gssapi signs in to a server that asks for GSSAPI authentication
// (pg_hba.conf's gss method) with the user's Kerberos credentials.
//
// Importing it does nothing: call [Register] once, before the first
// connection. It is apart from pgmo, which needs no Kerberos library, so that
// only a program that imports it links one.
//
// Everywhere but Windows the credentials are the ticket kinit stored in a
// file credential cache: KRB5CCNAME's, else /tmp/krb5cc_<uid>, with
// KRB5_CONFIG's configuration, else /etc/krb5.conf. The library is Go's own
// (no CGO), which cannot read a cache kept by the kernel, a daemon or macOS
// (KEYRING:, KCM:, API:). On Windows they are the signed-in user's, through
// SSPI, and there is nothing to set.
//
// The service is postgres/<host>: the host as the connection names it, or the
// host its DNS name is an alias of, as krb5.conf's dns_canonicalize_hostname
// says off Windows (by default the latter). The connection keywords krbsrvname (the
// service's name) and krbspn (the whole principal) replace it. The server
// proves who it is too (mutual authentication).
//
// Encrypting the connection with GSSAPI (hostgssenc) and the sspi method of a
// server on Windows are not supported, as pgx speaks neither.
package gssapi

import (
	"errors"
	"net"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
)

// Register makes the package the process's GSSAPI provider for pgx
// (pgconn.RegisterGSSProvider), which has one for every connection. Calls
// after the first do nothing.
func Register() { register() }

var register = sync.OnceFunc(func() {
	pgconn.RegisterGSSProvider(func() (pgconn.GSS, error) { return new(provider), nil })
})

// provider is one sign-in.
type provider struct{ exchange }

// exchange is what a platform implements: the first token for a service
// principal, then the server's answer to it; and the hosts to name in one.
var _ interface {
	hosts(host string) ([]string, error)
	GetInitTokenFromSPN(spn string) ([]byte, error)
	Continue(token []byte) (done bool, out []byte, err error)
} = (*exchange)(nil)

// GetInitToken is the first token for service on host.
func (p *provider) GetInitToken(host, service string) ([]byte, error) {
	if host == "" || strings.HasPrefix(host, "/") || strings.HasPrefix(host, "@") {
		return nil, errors.New("GSSAPI needs a host name; the connection is through a Unix-domain socket")
	}
	hosts, err := p.hosts(host)
	if err != nil {
		return nil, err
	}
	var refused []error
	for _, h := range hosts {
		token, err := p.GetInitTokenFromSPN(service + "/" + h)
		if err == nil {
			return token, nil
		}
		refused = append(refused, err)
	}
	return nil, errors.Join(refused...)
}

// canonicalHost is the name the service's principal has: host in lower case,
// or the name it is a DNS alias of.
func canonicalHost(host string, lookup func(string) (string, error)) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if net.ParseIP(host) != nil || host == "localhost" {
		return host
	}
	name, err := lookup(host)
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if err != nil || name == "" {
		return host
	}
	return name
}
