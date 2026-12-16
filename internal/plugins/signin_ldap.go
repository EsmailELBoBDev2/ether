package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/braedonsaunders/ether/internal/plugins/ldapdir"
	"github.com/braedonsaunders/ether/internal/plugins/signinwire"
)

func (m *Manager) callLDAPSignIn(ctx context.Context, id string, epoch uint64, req Request) (Response, error) {
	h := &host{m: m, plugin: id}
	record, grants, err := h.record(ctx)
	if err != nil || !m.effectiveRecord(record).Enabled || record.Shadow ||
		!record.Manifest.HasCapability(CapSignIn) || record.Manifest.RuntimeKind() != "hosted" ||
		record.Manifest.Ether.Runtime.SignInDriver != "ldap" || !DeclaresOperatorHosts(record.Manifest) ||
		grants.revoked("network") || grants.revoked("secrets") ||
		!slices.Contains(record.Manifest.Ether.Permissions.Secrets, "bindPassword") {
		return Response{}, ErrSignInUnavailable
	}
	row, err := m.store.requestSettings(ctx, id)
	if err != nil {
		return Response{}, ErrSignInUnavailable
	}
	settings, err := ldapdir.ParseSettings(runtimeContentSettings(record, row))
	if err != nil || m.CheckIndexerNetwork(settings.Address.Hostname()) != nil {
		return Response{}, ErrSignInUnavailable
	}
	if !grants.allowsOperatorURL(settings.Address) {
		m.noteBlockedOperatorHost(ctx, id, settings.Address.Host)
		return Response{}, ErrSignInUnavailable
	}
	// Read both the destination and its password from the same settings snapshot.
	password, err := m.store.openSecret(id, "bindPassword", row.Secrets["bindPassword"])
	if err != nil || password == "" || !m.ldapRuntimeCurrent(id, epoch) {
		return Response{}, ErrSignInUnavailable
	}

	var result signinwire.SignInIdentity
	switch req.Path {
	case signInPrefix + "verify":
		var input signinwire.SignInVerifyRequest
		if json.Unmarshal(req.Body, &input) != nil {
			return Response{}, ErrSignInUnavailable
		}
		result, err = settings.Verify(ctx, password, input.Username, input.Password)
	case signInPrefix + "find":
		var input signinwire.SignInFindRequest
		if json.Unmarshal(req.Body, &input) != nil {
			return Response{}, ErrSignInUnavailable
		}
		result, err = settings.Find(ctx, password, input.Username)
	case signInPrefix + "lookup":
		var input signinwire.SignInLookupRequest
		if json.Unmarshal(req.Body, &input) != nil {
			return Response{}, ErrSignInUnavailable
		}
		result, err = settings.Lookup(ctx, password, input.ExternalID)
	default:
		return Response{}, ErrSignInUnavailable
	}
	if err != nil || !m.ldapRuntimeCurrent(id, epoch) {
		return Response{}, ErrSignInUnavailable
	}
	body, err := json.Marshal(result)
	if err != nil {
		return Response{}, ErrSignInUnavailable
	}
	return Response{Status: http.StatusOK, Body: body}, nil
}

func (m *Manager) ldapRuntimeCurrent(id string, epoch uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runtimeEpoch[id] == epoch && !m.runtimeReplacing[id]
}
