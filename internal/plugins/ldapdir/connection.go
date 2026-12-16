package ldapdir

import (
	"context"
	"crypto/tls"
	"net"
	"time"

	"github.com/go-ldap/ldap/v3"
)

const (
	operationTimeout = 3 * time.Second
	maxGroups        = 256
)

type directory interface {
	Bind(string, string) error
	Search(*ldap.SearchRequest) (*ldap.SearchResult, error)
}

func (s Settings) connect(ctx context.Context) (directory, func(), error) {
	dialer := net.Dialer{Timeout: operationTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", s.Address.Host)
	if err != nil {
		return nil, nil, ErrDirectory
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	var transport net.Conn = raw
	if !s.startTLS {
		transport = tls.Client(raw, s.tlsConfig)
	}
	conn := ldap.NewConn(transport, !s.startTLS)
	closeConn := func() {
		stop()
		_ = raw.Close()
		_ = conn.Close()
	}
	// The underlying deadline covers blocking writes and the TLS handshake.
	// The LDAP library timeout also bounds the wait for each server response.
	conn.SetTimeout(operationTimeout)
	_ = raw.SetDeadline(time.Now().Add(operationTimeout))
	if s.startTLS {
		conn.Start()
		err = conn.StartTLS(s.tlsConfig)
	} else {
		err = transport.(*tls.Conn).HandshakeContext(ctx)
		if err == nil {
			conn.Start()
		}
	}
	if err != nil {
		stop()
		_ = raw.Close()
		if s.startTLS {
			_ = conn.Close()
		}
		return nil, nil, ErrDirectory
	}
	return deadlineDirectory{directory: conn, raw: raw, ad: s.ad}, closeConn, nil
}

// deadlineDirectory gives each operation its own socket deadline, including writes.
type deadlineDirectory struct {
	directory
	raw net.Conn
	ad  bool
}

func (d deadlineDirectory) Bind(dn, password string) error {
	if err := d.raw.SetDeadline(time.Now().Add(operationTimeout)); err != nil {
		return err
	}
	return d.directory.Bind(dn, password)
}

func (d deadlineDirectory) Search(req *ldap.SearchRequest) (*ldap.SearchResult, error) {
	if err := d.raw.SetDeadline(time.Now().Add(operationTimeout)); err != nil {
		return nil, err
	}
	// Keep AD searches in the selected domain when the base is the domain root.
	if d.ad && req.Scope == ldap.ScopeWholeSubtree {
		req.Controls = append(req.Controls, ldap.NewControlString(ldap.ControlTypeMicrosoftDomainScope, false, ""))
	}
	return d.directory.Search(req)
}

func search(d directory, base string, scope, limit int, filter string, attrs []string) ([]*ldap.Entry, error) {
	results, err := d.Search(searchRequest(base, scope, limit, filter, attrs))
	// Never follow referrals, which could redirect the search account to another server.
	if err != nil || len(results.Referrals) != 0 || len(results.Entries) > limit {
		return nil, ErrDirectory
	}
	return results.Entries, nil
}

func searchRequest(base string, scope, limit int, filter string, attrs []string) *ldap.SearchRequest {
	req := ldap.NewSearchRequest(base, scope, ldap.NeverDerefAliases, limit, int(operationTimeout/time.Second), false, filter, attrs, nil)
	req.EnforceSizeLimit = true
	return req
}
