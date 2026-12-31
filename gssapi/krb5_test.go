//go:build !windows

package gssapi

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-krb5/krb5/asn1tools"
	"github.com/go-krb5/krb5/crypto"
	kgss "github.com/go-krb5/krb5/gssapi"
	"github.com/go-krb5/krb5/iana/asn1apptag"
	"github.com/go-krb5/krb5/iana/etypeID"
	"github.com/go-krb5/krb5/iana/keyusage"
	"github.com/go-krb5/krb5/iana/msgtype"
	"github.com/go-krb5/krb5/messages"
	"github.com/go-krb5/krb5/types"
	"github.com/go-krb5/x/encoding/asn1"
)

func TestCanonicalHost(t *testing.T) {
	lookup := func(h string) (string, error) {
		switch h {
		case "db":
			return "DB1.Example.com.", nil
		case "plain.example.com":
			return "plain.example.com.", nil
		}
		return "", errors.New("no such host")
	}
	for in, want := range map[string]string{
		"db": "db1.example.com", "Plain.Example.COM": "plain.example.com", "gone.example.com.": "gone.example.com",
		"localhost": "localhost", "10.0.0.1": "10.0.0.1", "::1": "::1",
	} {
		if got := canonicalHost(in, lookup); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	for _, h := range []string{"", "/run/postgresql", "@abstract"} {
		if _, err := new(provider).GetInitToken(h, "postgres"); err == nil || !strings.Contains(err.Error(), "host name") {
			t.Errorf("%q: %v", h, err)
		}
	}
}

// cacheFile writes a credential cache (format 4) for alice@TEST whose one
// ticket is for server until end.
func cacheFile(t *testing.T, end time.Time, server ...string) string {
	var b bytes.Buffer
	num := func(n int) { _ = binary.Write(&b, binary.BigEndian, uint32(n)) }
	str := func(s string) { num(len(s)); b.WriteString(s) }
	principal := func(names ...string) {
		num(1)
		num(len(names))
		str("TEST")
		for _, n := range names {
			str(n)
		}
	}
	b.Write([]byte{5, 4, 0, 12, 0, 1, 0, 8, 0, 0, 0, 0, 0, 0, 0, 0})
	principal("alice")
	principal("alice")
	principal(server...)
	b.Write([]byte{0, 18})
	str(strings.Repeat("k", 32))
	for _, at := range []time.Time{end.Add(-time.Hour), end.Add(-time.Hour), end, end} {
		num(int(at.Unix()))
	}
	b.Write(make([]byte, 1+4+4+4)) // is_skey, flags, no addresses, no data
	str("ticket")
	str("")
	path := filepath.Join(t.TempDir(), "cc")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadCache(t *testing.T) {
	now := time.Now()
	good := cacheFile(t, now.Add(time.Minute), "krbtgt", "TEST")
	for _, name := range []string{good, "FILE:" + good} {
		t.Setenv("KRB5CCNAME", name)
		if c, err := loadCache(now); err != nil || c.DefaultPrincipal.Realm != "TEST" {
			t.Errorf("%s: %v", name, err)
		}
	}
	short := filepath.Join(t.TempDir(), "short")
	if err := os.WriteFile(short, []byte{5}, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		cacheFile(t, now.Add(-time.Minute), "krbtgt", "TEST"): "expired at",
		cacheFile(t, now.Add(time.Minute), "host", "db"):      "no Kerberos ticket in",
		filepath.Join(t.TempDir(), "none"):                    "run kinit",
		short:                                                 "too short",
		"KCM:":                                                "is not a file",
		"KEYRING:persistent:1000":                             "is not a file",
	} {
		t.Setenv("KRB5CCNAME", name)
		if _, err := loadCache(now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	conf, bad := filepath.Join(dir, "krb5.conf"), filepath.Join(dir, "bad.conf")
	for path, text := range map[string]string{
		conf: "[libdefaults]\n default_realm = TEST\n dns_lookup_kdc = false\n[realms]\n TEST = {\n  kdc = kdc.test:88\n }\n",
		bad:  "[realms]\n TEST {\n }\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KRB5_CONFIG", filepath.Join(dir, "none")+string(os.PathListSeparator)+conf)
	c, _, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if c.LibDefaults.DefaultRealm != "TEST" || !c.LibDefaults.DNSLookupKDC || c.LibDefaults.UDPPreferenceLimit != 1 {
		t.Errorf("%+v", c.LibDefaults)
	}
	if n, _, err := c.GetKDCs("TEST", true); err != nil || n != 1 {
		t.Errorf("KDCs: %d, %v", n, err)
	}
	t.Setenv("KRB5_CONFIG", filepath.Join(dir, "none"))
	if _, _, err := loadConfig(); err != nil {
		t.Errorf("no file: %v", err)
	}
	t.Setenv("KRB5_CONFIG", bad)
	if _, _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), bad) {
		t.Errorf("bad file: %v", err)
	}
}

// answer is a server's token to a sign-in at ctime, cusec, under key.
func answer(t *testing.T, key types.EncryptionKey, ctime time.Time, cusec int) []byte {
	t.Helper()
	must := func(b []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	part := asn1tools.AddASNAppTag(must(asn1.Marshal(messages.EncAPRepPart{CTime: ctime, Cusec: cusec})), asn1apptag.EncAPRepPart)
	enc, err := crypto.GetEncryptedData(part, key, keyusage.AP_REP_ENCPART, 0)
	if err != nil {
		t.Fatal(err)
	}
	rep := asn1tools.AddASNAppTag(must(asn1.Marshal(messages.APRep{PVNO: 5, MsgType: msgtype.KRB_AP_REP, EncPart: enc})), asn1apptag.APREP)
	oid := must(asn1.Marshal(kgss.OIDKRB5.OID()))
	return asn1tools.AddASNAppTag(append(append(oid, 2, 0), rep...), 0)
}

// The server is believed only when it answers this sign-in, under the key.
func TestContinue(t *testing.T) {
	key := func(c string) types.EncryptionKey {
		return types.EncryptionKey{KeyType: etypeID.AES256_CTS_HMAC_SHA1_96, KeyValue: []byte(strings.Repeat(c, 32))}
	}
	now := time.Now().UTC().Truncate(time.Second)
	e := &exchange{key: key("k"), auth: types.Authenticator{CTime: now, Cusec: 7}}
	if done, out, err := e.Continue(answer(t, e.key, now, 7)); !done || out != nil || err != nil {
		t.Errorf("right answer: %v %v %v", done, out, err)
	}
	for name, token := range map[string][]byte{
		"another key":  answer(t, key("x"), now, 7),
		"another time": answer(t, e.key, now.Add(time.Second), 7),
		"another µs":   answer(t, e.key, now, 8),
	} {
		if done, _, err := e.Continue(token); done || err == nil || !strings.Contains(err.Error(), "did not prove its identity") {
			t.Errorf("%s: %v %v", name, done, err)
		}
	}
	for name, token := range map[string][]byte{"empty": nil, "noise": []byte("noise")} {
		if done, _, err := e.Continue(token); done || err == nil {
			t.Errorf("%s: %v %v", name, done, err)
		}
	}
}

// Fedora's and RHEL's own configuration, whose dns_canonicalize_hostname is
// not a boolean, is read, and the setting says which names are asked for.
func TestCanonicalizeSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "krb5.conf")
	t.Setenv("KRB5_CONFIG", path)
	for value, want := range map[string][]string{
		"":                                      {"db1.example.com"},
		"dns_canonicalize_hostname = true":      {"db1.example.com"},
		"dns_canonicalize_hostname = false":     {"db.example.com"},
		"dns_canonicalize_hostname = fallback":  {"db.example.com", "db1.example.com"},
		" dns_canonicalize_hostname=Fallback  ": {"db.example.com", "db1.example.com"},
	} {
		text := "includedir /etc/krb5.conf.d/\n[logging]\n    default = FILE:/var/log/krb5libs.log\n[libdefaults]\n    " + value + `
    dns_lookup_realm = false
    ticket_lifetime = 24h
    renew_lifetime = 7d
    forwardable = true
    rdns = false
    pkinit_anchors = FILE:/etc/pki/tls/certs/ca-bundle.crt
    spake_preauth_groups = edwards25519
    qualify_shortname = ""
    default_realm = TEST
    default_ccache_name = KEYRING:persistent:%{uid}
[realms]
 TEST = {
     kdc = kdc.example.com
 }
`
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, canon, err := loadConfig()
		if err != nil {
			t.Errorf("%q: %v", value, err)
			continue
		}
		if cfg.LibDefaults.DefaultRealm != "TEST" || len(cfg.Realms) != 1 {
			t.Errorf("%q: the rest was not read: %+v", value, cfg.LibDefaults)
		}
		got := serviceHosts("DB.example.com", canon, func(string) (string, error) { return "db1.example.com.", nil })
		if !slices.Equal(got, want) {
			t.Errorf("%q: hosts %v, want %v", value, got, want)
		}
	}
}
