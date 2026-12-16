package ldapdir

import (
	"encoding/binary"
	"sort"
	"strconv"

	"github.com/go-ldap/ldap/v3"
	"github.com/google/uuid"

	"github.com/braedonsaunders/ether/internal/plugins/signinwire"
)

const maxGroupDepth = 12

func (s Settings) groups(d directory, user *ldap.Entry) ([]signinwire.SignInGroup, error) {
	attribute := "entryUUID"
	if s.ad {
		attribute = "objectGUID"
	}
	attrs := []string{"cn", attribute}
	var entries []*ldap.Entry
	var err error
	if s.ad {
		entries, err = s.adGroups(d, user, attrs)
	} else {
		entries, err = s.openLDAPGroups(d, user, append(attrs, "memberOf"))
	}
	if err != nil {
		return nil, err
	}
	seen := make(map[uuid.UUID]bool)
	var groups []signinwire.SignInGroup
	for _, entry := range entries {
		id, err := storedID(entry, attribute)
		if err != nil || id == uuid.Nil {
			return nil, ErrDirectory
		}
		if !seen[id] {
			seen[id] = true
			groups = append(groups, signinwire.SignInGroup{ID: id.String(), Name: entry.GetEqualFoldAttributeValue("cn")})
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })
	return groups, nil
}

func (s Settings) adGroups(d directory, user *ldap.Entry, attrs []string) ([]*ldap.Entry, error) {
	chain := func(dn string) string {
		return "(member:1.2.840.113556.1.4.1941:=" + ldap.EscapeFilter(dn) + ")"
	}
	membership := chain(user.DN)
	// AD stores the primary group as a RID on the user, outside memberOf.
	sid := user.GetEqualFoldRawAttributeValue("objectSid")
	rid, err := strconv.ParseUint(user.GetEqualFoldAttributeValue("primaryGroupID"), 10, 32)
	if err != nil || len(sid) < 12 || sid[1] == 0 || len(sid) != 8+4*int(sid[1]) {
		return nil, ErrDirectory
	}
	groupSID := append([]byte(nil), sid...)
	binary.LittleEndian.PutUint32(groupSID[len(groupSID)-4:], uint32(rid))
	primaryFilter := "(objectSid=" + ldap.EscapeFilter(string(groupSID)) + ")"
	primary, err := search(d, s.groupBase, ldap.ScopeWholeSubtree, 1, "(&(objectClass=group)"+primaryFilter+")", []string{"1.1"})
	if err != nil {
		return nil, err
	}
	if len(primary) == 1 {
		membership = "(|" + membership + primaryFilter + chain(primary[0].DN) + ")"
	}
	return search(d, s.groupBase, ldap.ScopeWholeSubtree, maxGroups, "(&"+s.groupFilter+membership+")", attrs)
}

func (s Settings) openLDAPGroups(d directory, user *ldap.Entry, attrs []string) ([]*ldap.Entry, error) {
	base, err := ldap.ParseDN(s.groupBase)
	if err != nil {
		return nil, ErrDirectory
	}
	queue := []*ldap.Entry{user}
	seen := make(map[string]bool)
	var groups []*ldap.Entry
	for depth := 0; len(queue) != 0; depth++ {
		var next []*ldap.Entry
		add := func(entry *ldap.Entry) error {
			dn, err := ldap.ParseDN(entry.DN)
			if err != nil {
				return ErrDirectory
			}
			// Preserve case-sensitive DN values. Group IDs also deduplicate aliases
			// that the server returned with equivalent spellings.
			key := dn.String()
			if seen[key] {
				return nil
			}
			if depth == maxGroupDepth || len(groups) == maxGroups {
				return ErrDirectory
			}
			seen[key] = true
			groups = append(groups, entry)
			next = append(next, entry)
			return nil
		}
		for _, member := range queue {
			value := ldap.EscapeFilter(member.DN)
			filter := "(&" + s.groupFilter + "(|(member=" + value + ")(uniqueMember=" + value + ")))"
			parents, err := search(d, s.groupBase, ldap.ScopeWholeSubtree, maxGroups, filter, attrs)
			if err != nil {
				return nil, err
			}
			for _, parent := range parents {
				if err := add(parent); err != nil {
					return nil, err
				}
			}
			for _, raw := range member.GetEqualFoldAttributeValues("memberOf") {
				dn, err := ldap.ParseDN(raw)
				if err != nil {
					return nil, ErrDirectory
				}
				if seen[dn.String()] || (!base.EqualFold(dn) && !base.AncestorOfFold(dn)) {
					continue
				}
				found, err := search(d, raw, ldap.ScopeBaseObject, 1, s.groupFilter, attrs)
				if err != nil {
					return nil, err
				}
				if len(found) == 1 {
					if err := add(found[0]); err != nil {
						return nil, err
					}
				}
			}
		}
		queue = next
	}
	return groups, nil
}
