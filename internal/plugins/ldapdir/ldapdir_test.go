package ldapdir

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"
)

func TestExactFilterEscapesLogin(t *testing.T) {
	s := Settings{login: "uid", userFilter: "(altLogin={username})"}
	got := s.exactFilter("*)(uid=*)\\\x00é")
	const escaped = `\2a\29\28uid=\2a\29\5c\00\c3\a9`
	if want := "(&(uid=" + escaped + ")(altLogin=" + escaped + "))"; got != want {
		t.Fatalf("filter = %q, want %q", got, want)
	}
	if _, err := ldap.CompileFilter(got); err != nil {
		t.Fatal(err)
	}
}

func TestObjectGUIDRoundTrip(t *testing.T) {
	raw, err := hex.DecodeString("33221100554477668899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	entry := &ldap.Entry{Attributes: []*ldap.EntryAttribute{{Name: "objectGUID", ByteValues: [][]byte{raw}}}}
	id, err := storedID(entry, "objectGUID")
	if err != nil || id.String() != "00112233-4455-6677-8899-aabbccddeeff" {
		t.Fatalf("GUID = %s, error %v", id, err)
	}
	if got, want := idAssertion(id, "objectGUID"), `(objectGUID=\33\22\11\00\55\44\77\66\88\99\aa\bb\cc\dd\ee\ff)`; got != want {
		t.Fatalf("filter = %s, want %s", got, want)
	}
}

type fakeDirectory struct {
	entries []*ldap.Entry
}

func (d fakeDirectory) Bind(string, string) error { return errors.New("unexpected bind") }

func (d fakeDirectory) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	result := new(ldap.SearchResult)
	for _, entry := range d.entries {
		if r.Scope == ldap.ScopeBaseObject && entry.DN == r.BaseDN {
			result.Entries = append(result.Entries, entry)
		}
		for _, member := range entry.GetEqualFoldAttributeValues("member") {
			if r.Scope == ldap.ScopeWholeSubtree && strings.Contains(r.Filter, "(member="+ldap.EscapeFilter(member)+")") {
				result.Entries = append(result.Entries, entry)
				break
			}
		}
	}
	return result, nil
}

func TestNestedOpenLDAPGroups(t *testing.T) {
	const base = "ou=groups,dc=example"
	const child = "cn=child," + base
	const parent = "cn=parent," + base
	user := ldap.NewEntry("uid=viewer,dc=example", map[string][]string{"memberOf": {child}})
	d := fakeDirectory{entries: []*ldap.Entry{
		ldap.NewEntry(child, map[string][]string{"memberOf": {parent}, "cn": {"child"}, "entryUUID": {"11111111-1111-4111-8111-111111111111"}}),
		ldap.NewEntry(parent, map[string][]string{"member": {child}, "memberOf": {child}, "cn": {"parent"}, "entryUUID": {"22222222-2222-4222-8222-222222222222"}}),
	}}
	s := Settings{groupBase: base, groupFilter: "(objectClass=groupOfNames)"}
	groups, err := s.groups(d, user)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, group := range groups {
		names = append(names, group.Name)
	}
	if !slices.Equal(names, []string{"child", "parent"}) {
		t.Fatalf("groups = %v", groups)
	}
}

func TestOpenLDAPGroupDepthFailsWithoutPartialAccess(t *testing.T) {
	const base = "ou=groups,dc=example"
	user := ldap.NewEntry("uid=viewer,dc=example", nil)
	member := user.DN
	d := fakeDirectory{}
	for i := 0; i <= maxGroupDepth; i++ {
		dn := fmt.Sprintf("cn=group%d,%s", i, base)
		d.entries = append(d.entries, ldap.NewEntry(dn, map[string][]string{"member": {member}}))
		member = dn
	}
	s := Settings{groupBase: base, groupFilter: "(objectClass=groupOfNames)"}
	if groups, err := s.openLDAPGroups(d, user, nil); groups != nil || !errors.Is(err, ErrDirectory) {
		t.Fatalf("groups = %v, error %v", groups, err)
	}
}
