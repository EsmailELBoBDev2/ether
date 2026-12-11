package app

import (
	"context"
	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/identity"
	"github.com/braedonsaunders/ether/internal/plugins"
)

func (a *App) wireSignInProviders(local *identity.Local, grants *identity.Grants) {
	identity.ConnectSignInProviders(local, grants, func() []config.SignInProvider {
		return a.cfg.Read().SignInProviders
	}, func() identity.SignInBackend {
		if mgr := a.pluginManager(); mgr != nil {
			return mgr
		}
		return nil
	}, a.users.RefreshViewers)
}

func (a *App) signInPluginChoices(ctx context.Context) ([]admin.SignInChoice, error) {
	out := []admin.SignInChoice{}
	mgr := a.pluginManager()
	if mgr == nil {
		return out, nil
	}
	records, err := mgr.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		if record.Manifest.HasCapability(plugins.CapSignIn) {
			out = append(out, admin.SignInChoice{ID: record.ID, Name: record.Name})
		}
	}
	return out, nil
}
