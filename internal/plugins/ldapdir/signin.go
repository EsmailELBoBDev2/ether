package ldapdir

import (
	"context"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/go-ldap/ldap/v3"
	"github.com/google/uuid"

	"github.com/braedonsaunders/ether/internal/plugins/signinwire"
)

type identity = signinwire.SignInIdentity

func storedID(entry *ldap.Entry, attribute string) (uuid.UUID, error) {
	if attribute == "objectGUID" {
		value := entry.GetEqualFoldRawAttributeValue(attribute)
		if len(value) != 16 {
			return uuid.Nil, ErrDirectory
		}
		id := uuid.UUID(value)
		binary.BigEndian.PutUint32(id[:4], binary.LittleEndian.Uint32(value[:4]))
		binary.BigEndian.PutUint16(id[4:6], binary.LittleEndian.Uint16(value[4:6]))
		binary.BigEndian.PutUint16(id[6:8], binary.LittleEndian.Uint16(value[6:8]))
		return id, nil
	}
	return uuid.Parse(entry.GetEqualFoldAttributeValue(attribute))
}

func idAssertion(id uuid.UUID, attribute string) string {
	if attribute == "entryUUID" {
		return "(entryUUID=" + id.String() + ")"
	}
	binary.LittleEndian.PutUint32(id[:4], binary.BigEndian.Uint32(id[:4]))
	binary.LittleEndian.PutUint16(id[4:6], binary.BigEndian.Uint16(id[4:6]))
	binary.LittleEndian.PutUint16(id[6:8], binary.BigEndian.Uint16(id[6:8]))
	var value strings.Builder
	for _, b := range id {
		fmt.Fprintf(&value, "\\%02x", b)
	}
	return "(objectGUID=" + value.String() + ")"
}

func (s Settings) Verify(ctx context.Context, bindPassword, username, password string) (identity, error) {
	if password == "" || strings.TrimSpace(username) == "" {
		return identity{}, nil
	}
	return s.resolve(ctx, bindPassword, username, "", password)
}

func (s Settings) Find(ctx context.Context, bindPassword, username string) (identity, error) {
	if strings.TrimSpace(username) == "" || len(username) > 128 {
		return identity{}, nil
	}
	return s.resolve(ctx, bindPassword, username, "", "")
}

func (s Settings) Lookup(ctx context.Context, bindPassword, externalID string) (identity, error) {
	id, err := uuid.Parse(externalID)
	if err != nil || id.String() != externalID {
		return identity{}, ErrDirectory
	}
	return s.resolve(ctx, bindPassword, "", idAssertion(id, s.id), "")
}

func (s Settings) resolve(ctx context.Context, bindPassword, username, assertion, password string) (identity, error) {
	if bindPassword == "" {
		return identity{}, ErrDirectory
	}
	d, closeDirectory, err := s.connect(ctx)
	if err != nil {
		return identity{}, err
	}
	defer closeDirectory()
	if err := d.Bind(s.bindDN, bindPassword); err != nil {
		return identity{}, ErrDirectory
	}

	filter := s.exactFilter(username)
	if assertion != "" {
		filter = s.lookupFilter(assertion)
	}
	attrs := []string{s.login, s.id, s.name, s.email}
	if s.ad {
		attrs = append(attrs, "userAccountControl", "objectSid", "primaryGroupID")
	} else {
		attrs = append(attrs, "memberOf")
	}
	result, err := d.Search(searchRequest(s.userBase, ldap.ScopeWholeSubtree, 2, filter, attrs))
	if err != nil && !ambiguousSearch(result, err) {
		return identity{}, ErrDirectory
	}
	if len(result.Referrals) != 0 {
		return identity{}, ErrDirectory
	}
	if len(result.Entries) == 0 || (len(result.Entries) > 1 && assertion == "") {
		return identity{}, nil
	}
	if len(result.Entries) != 1 {
		return identity{}, ErrDirectory
	}
	user := result.Entries[0]

	if assertion != "" && strings.Contains(s.userFilter, "{username}") {
		login := user.GetEqualFoldAttributeValue(s.login)
		if login == "" {
			return identity{}, ErrDirectory
		}
		matches, err := search(d, user.DN, ldap.ScopeBaseObject, 1, "(&"+assertion+s.exactFilter(login)+")", []string{"1.1"})
		if err != nil {
			return identity{}, err
		}
		if len(matches) == 0 {
			return identity{}, nil
		}
	}
	if password != "" {
		if dn, err := ldap.ParseDN(user.DN); err != nil || len(dn.RDNs) == 0 {
			return identity{}, ErrDirectory
		}
		// Keep the service connection bound to the search account for group reads.
		userConnection, closeUser, err := s.connect(ctx)
		if err != nil {
			return identity{}, err
		}
		err = userConnection.Bind(user.DN, password)
		closeUser()
		if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) {
			return identity{}, nil
		}
		if err != nil {
			return identity{}, ErrDirectory
		}
	}

	id, err := storedID(user, s.id)
	if err != nil || id == uuid.Nil {
		return identity{}, ErrDirectory
	}
	if s.ad {
		flags, err := strconv.ParseUint(user.GetEqualFoldAttributeValue("userAccountControl"), 10, 32)
		if err != nil {
			return identity{}, ErrDirectory
		}
		if flags&2 != 0 {
			if password != "" {
				return identity{ExternalID: id.String()}, nil
			}
			return identity{}, nil
		}
	}

	groups, err := s.groups(d, user)
	if err != nil {
		return identity{}, err
	}
	return identity{Active: true, ExternalID: id.String(),
		DisplayName: user.GetEqualFoldAttributeValue(s.name),
		Email:       user.GetEqualFoldAttributeValue(s.email), Groups: groups}, nil
}

func ambiguousSearch(result *ldap.SearchResult, err error) bool {
	return result != nil && len(result.Entries) >= 2 &&
		(ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) || err == ldap.ErrSizeLimitExceeded)
}
