// Package ldapdir implements Ether's built-in LDAP sign-in driver.
package ldapdir

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-ldap/ldap/v3"
)

var ErrDirectory = errors.New("directory sign-in unavailable")

var attributeName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

type Settings struct {
	Address                              *url.URL
	startTLS                             bool
	tlsConfig                            *tls.Config
	bindDN, userBase, groupBase          string
	ad                                   bool
	login, id, name, email               string
	accountType, userFilter, groupFilter string
}

func ParseSettings(values map[string]any) (Settings, error) {
	text := func(key string) string {
		value, _ := values[key].(string)
		return strings.TrimSpace(value)
	}
	address, err := url.Parse(text("directoryAddress"))
	if err != nil || address.Hostname() == "" || address.User != nil || address.RawQuery != "" ||
		address.ForceQuery || address.Fragment != "" || (address.Path != "" && address.Path != "/") {
		return Settings{}, ErrDirectory
	}
	port := address.Port()
	switch address.Scheme {
	case "ldap":
		if port == "" {
			port = "389"
		}
	case "ldaps":
		if port == "" {
			port = "636"
		}
	default:
		return Settings{}, ErrDirectory
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return Settings{}, ErrDirectory
	}
	address.Host = net.JoinHostPort(address.Hostname(), port)
	skipVerify, _ := values["skipVerify"].(bool)
	s := Settings{
		Address: address, startTLS: address.Scheme == "ldap",
		tlsConfig: &tls.Config{ServerName: address.Hostname(), MinVersion: tls.VersionTLS12, InsecureSkipVerify: skipVerify},
		bindDN:    text("bindDN"), userBase: text("userBase"), groupBase: text("groupBase"),
		login: text("loginAttribute"), id: text("idAttribute"), name: text("nameAttribute"), email: text("emailAttribute"),
	}
	if pem := text("certificateAuthority"); pem != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(pem)) {
			return Settings{}, ErrDirectory
		}
		s.tlsConfig.RootCAs = roots
	}
	if s.groupBase == "" {
		s.groupBase = s.userBase
	}
	for _, raw := range []string{s.bindDN, s.userBase, s.groupBase} {
		if dn, err := ldap.ParseDN(raw); err != nil || len(dn.RDNs) == 0 {
			return Settings{}, ErrDirectory
		}
	}

	var login, id, name, group string
	switch text("preset") {
	case "", "ad":
		s.ad = true
		s.userFilter, s.groupFilter = text("adUserFilter"), text("adGroupFilter")
		s.accountType = "(&(objectCategory=person)(objectClass=user))"
		login, id, name, group = "sAMAccountName", "objectGUID", "displayName", "(objectClass=group)"
	case "openldap":
		s.userFilter, s.groupFilter = text("openLDAPUserFilter"), text("openLDAPGroupFilter")
		s.accountType = "(objectClass=inetOrgPerson)"
		login, id, name = "uid", "entryUUID", "cn"
		group = "(|(objectClass=groupOfNames)(objectClass=groupOfUniqueNames))"
	default:
		return Settings{}, ErrDirectory
	}
	if s.login == "" {
		s.login = login
	}
	if s.id == "" || s.id == "auto" {
		s.id = id
	}
	if s.name == "" {
		s.name = name
	}
	if s.email == "" {
		s.email = "mail"
	}
	if s.groupFilter == "" {
		s.groupFilter = group
	}
	if s.id != "objectGUID" && s.id != "entryUUID" {
		return Settings{}, ErrDirectory
	}
	for _, attribute := range []string{s.login, s.name, s.email} {
		if !attributeName.MatchString(attribute) {
			return Settings{}, ErrDirectory
		}
	}
	for _, filter := range []string{s.exactFilter("example"), s.groupFilter} {
		if _, err := ldap.CompileFilter(filter); err != nil {
			return Settings{}, ErrDirectory
		}
	}
	return s, nil
}

func (s Settings) exactFilter(username string) string {
	escaped := ldap.EscapeFilter(username)
	filter := "(" + s.login + "=" + escaped + ")"
	if s.userFilter != "" {
		return "(&" + filter + strings.ReplaceAll(s.userFilter, "{username}", escaped) + ")"
	}
	return "(&" + filter + s.accountType + ")"
}

func (s Settings) lookupFilter(assertion string) string {
	if s.userFilter == "" {
		return "(&" + s.accountType + assertion + ")"
	}
	if strings.Contains(s.userFilter, "{username}") {
		return assertion
	}
	return "(&" + s.userFilter + assertion + ")"
}
