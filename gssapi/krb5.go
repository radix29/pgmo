//go:build !windows

package gssapi

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-krb5/krb5/client"
	"github.com/go-krb5/krb5/config"
	"github.com/go-krb5/krb5/credentials"
	"github.com/go-krb5/krb5/crypto"
	kgss "github.com/go-krb5/krb5/gssapi"
	"github.com/go-krb5/krb5/iana/flags"
	"github.com/go-krb5/krb5/iana/keyusage"
	"github.com/go-krb5/krb5/iana/nametype"
	"github.com/go-krb5/krb5/messages"
	"github.com/go-krb5/krb5/spnego"
	"github.com/go-krb5/krb5/types"
)

// exchange is a sign-in with the ticket in the credential cache. The tokens
// are Kerberos's own (RFC 4121), as libpq's are, not SPNEGO's around them.
type exchange struct {
	key  types.EncryptionKey
	auth types.Authenticator
}

func (e *exchange) GetInitTokenFromSPN(spn string) ([]byte, error) {
	cfg, _, err := loadConfig()
	if err != nil {
		return nil, err
	}
	cache, err := loadCache(time.Now())
	if err != nil {
		return nil, err
	}
	cl, err := client.NewFromCCache(cache, cfg, client.DisablePAFXFAST(true))
	if err != nil {
		return nil, fmt.Errorf("the Kerberos credential cache: %w", err)
	}
	defer cl.Destroy()
	ticket, key, err := serviceTicket(cl, cache, spn)
	if err != nil {
		return nil, fmt.Errorf("no Kerberos ticket for %s: %w", spn, err)
	}
	// Mutual, so that the server answers with a token: one that need not
	// says nothing more, and pgx waits for its answer.
	token, err := spnego.NewKRB5TokenAPREQ(cl, ticket, key,
		[]int{kgss.ContextFlagMutual, kgss.ContextFlagInteg}, []int{flags.APOptionMutualRequired})
	if err != nil {
		return nil, err
	}
	b, err := token.Marshal()
	if err != nil {
		return nil, err
	}
	// The token keeps what it sent only encrypted.
	if err := token.APReq.DecryptAuthenticator(key); err != nil {
		return nil, err
	}
	e.key, e.auth = key, token.APReq.Authenticator
	return b, nil
}

// serviceTicket is spn's ticket: the cache's, or one the user's own realm
// gives for the ticket-granting ticket, following its referrals. Not
// client.GetServiceTicket, which signs in again, with a password a cache has
// not got, once a ticket has a sixth of its life left.
func serviceTicket(cl *client.Client, cache *credentials.CCache, spn string) (messages.Ticket, types.EncryptionKey, error) {
	if ticket, key, ok := cl.GetCachedTicket(spn); ok {
		return ticket, key, nil
	}
	tgt, _ := grantingTicket(cache) // loadCache found it
	var ticket messages.Ticket
	if err := ticket.Unmarshal(tgt.Ticket); err != nil {
		return ticket, types.EncryptionKey{}, err
	}
	_, rep, err := cl.TGSREQGenerateAndExchange(types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, spn),
		cache.DefaultPrincipal.Realm, ticket, tgt.Key, false)
	if err != nil {
		return ticket, types.EncryptionKey{}, err
	}
	return rep.Ticket, rep.DecryptedEncPart.Key, nil
}

// Continue checks the server's answer: the time the first token carried, under
// the key only the service and the user have.
func (e *exchange) Continue(token []byte) (bool, []byte, error) {
	var t spnego.KRB5Token
	if err := t.Unmarshal(token); err != nil {
		return false, nil, err
	}
	if t.IsKRBError() {
		return false, nil, t.KRBError
	}
	if !t.IsAPRep() {
		return false, nil, errors.New("the server's Kerberos answer is not one to a sign-in")
	}
	plain, err := crypto.DecryptEncPart(t.APRep.EncPart, e.key, keyusage.AP_REP_ENCPART)
	if err != nil {
		return false, nil, fmt.Errorf("the server did not prove its identity: %w", err)
	}
	var part messages.EncAPRepPart
	if err := part.Unmarshal(plain); err != nil {
		return false, nil, fmt.Errorf("the server did not prove its identity: %w", err)
	}
	if part.CTime.Unix() != e.auth.CTime.Unix() || part.Cusec != e.auth.Cusec {
		return false, nil, errors.New("the server did not prove its identity: its answer is to another sign-in")
	}
	return true, nil, nil
}

// canonicalize is dns_canonicalize_hostname: whether a service's host is the
// name the connection's is a DNS alias of (the default), the connection's own,
// or its own and then the other.
type canonicalize int

const (
	canonicalizeAlways canonicalize = iota
	canonicalizeNever
	canonicalizeLast
)

var canonicalizeFallback = regexp.MustCompile(`(?im)^[ \t]*dns_canonicalize_hostname[ \t]*=[ \t]*"?fallback"?[ \t\r]*$`)

// serviceHosts are the names to ask for host's service by, in order.
func serviceHosts(host string, canon canonicalize, lookup func(string) (string, error)) []string {
	own := strings.ToLower(strings.TrimSuffix(host, "."))
	if canon == canonicalizeNever {
		return []string{own}
	}
	other := canonicalHost(host, lookup)
	if canon == canonicalizeAlways || other == own {
		return []string{other}
	}
	return []string{own, other}
}

// hosts are serviceHosts as the configuration has it.
func (*exchange) hosts(host string) ([]string, error) {
	_, canon, err := loadConfig()
	if err != nil {
		return nil, err
	}
	return serviceHosts(host, canon, net.LookupCNAME), nil
}

// loadConfig reads the Kerberos configuration: the first of KRB5_CONFIG's
// files there is, else /etc/krb5.conf. With none, realms and their servers
// come from DNS, as they do for a realm the file gives no server. canon is its
// dns_canonicalize_hostname.
func loadConfig() (cfg *config.Config, canon canonicalize, err error) {
	paths := []string{"/etc/krb5.conf"}
	if v := os.Getenv("KRB5_CONFIG"); v != "" {
		paths = filepath.SplitList(v)
	}
	cfg = config.New()
	for _, p := range paths {
		text, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, canon, fmt.Errorf("the Kerberos configuration: %w", err)
		}
		// The library takes a boolean alone, and refuses the whole file for the
		// "fallback" Fedora and RHEL ship.
		plain := canonicalizeFallback.ReplaceAllString(string(text), "")
		cfg, err = config.NewFromString(plain)
		if _, partly := errors.AsType[config.UnsupportedDirective](err); err != nil && !partly {
			return nil, canon, fmt.Errorf("the Kerberos configuration %s: %w", p, err)
		}
		switch {
		case plain != string(text):
			canon = canonicalizeLast
		case !cfg.LibDefaults.DNSCanonicalizeHostname:
			canon = canonicalizeNever
		}
		break
	}
	cfg.LibDefaults.DNSLookupKDC = true
	// TCP: a ticket naming many groups does not fit UDP.
	cfg.LibDefaults.UDPPreferenceLimit = 1
	return cfg, canon, nil
}

// loadCache reads the user's credential cache and checks it can sign in at
// now.
func loadCache(now time.Time) (*credentials.CCache, error) {
	name := os.Getenv("KRB5CCNAME")
	if name == "" {
		name = fmt.Sprintf("/tmp/krb5cc_%d", os.Getuid())
	}
	path := strings.TrimPrefix(name, "FILE:")
	if kind, _, ok := strings.Cut(path, ":"); ok && !strings.Contains(kind, "/") {
		return nil, fmt.Errorf("the Kerberos credential cache %s is not a file: set KRB5CCNAME to FILE:<path> and run kinit", name)
	}
	cache, err := credentials.LoadCCache(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no Kerberos ticket: there is no credential cache %s (run kinit; KRB5CCNAME names another)", path)
	}
	if err != nil {
		return nil, fmt.Errorf("the Kerberos credential cache %s: %w", path, err)
	}
	tgt, ok := grantingTicket(cache)
	if !ok {
		return nil, fmt.Errorf("no Kerberos ticket in %s: run kinit", path)
	}
	if !tgt.EndTime.After(now) {
		return nil, fmt.Errorf("the Kerberos ticket in %s expired at %s: run kinit", path, tgt.EndTime.Local().Format("2006-01-02 15:04:05"))
	}
	return cache, nil
}

// grantingTicket is cache's ticket-granting ticket for the user's own realm.
func grantingTicket(cache *credentials.CCache) (*credentials.Credential, bool) {
	return cache.GetEntry(types.PrincipalName{
		NameType:   nametype.KRB_NT_SRV_INST,
		NameString: []string{"krbtgt", cache.DefaultPrincipal.Realm},
	})
}
