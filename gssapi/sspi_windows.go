package gssapi

import (
	"net"

	"github.com/alexbrainman/sspi"
	"github.com/alexbrainman/sspi/kerberos"
)

// exchange is a sign-in as the Windows user, by SSPI's Kerberos package: not
// Negotiate, whose NTLM a server's GSSAPI does not take.
type exchange struct {
	cred *sspi.Credentials
	ctx  *kerberos.ClientContext
}

// hosts are the names to ask for host's service by.
func (*exchange) hosts(host string) ([]string, error) {
	return []string{canonicalHost(host, net.LookupCNAME)}, nil
}

func (e *exchange) GetInitTokenFromSPN(spn string) ([]byte, error) {
	cred, err := kerberos.AcquireCurrentUserCredentials()
	if err != nil {
		return nil, err
	}
	e.cred = cred
	ctx, _, token, err := kerberos.NewClientContextWithFlags(cred, spn, sspi.ISC_REQ_CONNECTION|sspi.ISC_REQ_MUTUAL_AUTH)
	if err != nil {
		e.release()
		return nil, err
	}
	e.ctx = ctx
	return token, nil
}

func (e *exchange) Continue(token []byte) (bool, []byte, error) {
	done, out, err := e.ctx.Update(token)
	if done || err != nil {
		e.release()
	}
	return done, out, err
}

func (e *exchange) release() {
	_ = e.ctx.Release() // nil is fine
	_ = e.cred.Release()
	e.ctx, e.cred = nil, nil
}
