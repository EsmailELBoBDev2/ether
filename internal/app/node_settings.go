package app

import (
	"errors"

	"github.com/braedonsaunders/ether/internal/config"
)

// validateNodeSettings runs before storage and role-dependent components are
// constructed. database must include deployment environment overrides. Replace
// the full-server guard when isolated specialist services and remote execution
// are wired; membership metadata alone does not enable a specialist runtime.
func validateNodeSettings(server config.Server, database config.Database) error {
	if err := server.ValidateNodeSettings(database); err != nil {
		return err
	}
	if !server.NodeRoles.FullServer() {
		return errors.New("specialist runtime is not yet enabled; use the full-server role set or leave node roles unset")
	}
	return nil
}

// A private deployment runtime is mandatory for isolated specialist roles —
// either an explicit ETHER_DEPLOYMENT_FILE or an auto-managed runtime prepared
// for a clustered PostgreSQL database. Standalone databases, background-only
// roles, and unsupported multi-role subsets always stay fail-closed rejected.
func (a *App) validateRuntimeSettings(server config.Server, database config.Database) error {
	if a.deployment != nil && specialistSingletonRole(server.NodeRoles) {
		if a.deployment.autoManaged && !database.Clustered() {
			return validateNodeSettings(server, database)
		}
		return server.ValidateNodeSettings(database)
	}
	return validateNodeSettings(server, database)
}

// Both explicit deployments and auto-managed PostgreSQL clusters run each
// specialist as exactly one role (server, source, transcode or delivery).
// Background-only and combined subsets have no complete construction/route
// contract and stay refused.
func specialistSingletonRole(roles config.NodeRoles) bool {
	if len(roles) != 1 {
		return false
	}
	switch roles[0] {
	case config.RoleServer, config.RoleSource, config.RoleTranscode, config.RoleDelivery, config.RoleLiveTV:
		return true
	default:
		return false
	}
}
