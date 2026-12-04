package app

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/collections"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/core"
	"github.com/braedonsaunders/ether/internal/frontend/kit/route"
	"github.com/google/uuid"
)

func (c *librariesConsole) arrIntegrationsHandler() http.Handler {
	mux := &route.Mux{}
	mux.HandleFunc("GET /{$}", c.listArrIntegrations)
	mux.HandleFunc("POST /{$}", c.saveArrIntegration)
	mux.HandleFunc("POST /test", c.testArrIntegration)
	mux.HandleFunc("POST /options", c.arrOptions)
	mux.HandleFunc("POST /title", c.arrTitleAction)
	mux.HandleFunc("POST /title/state", c.arrTitleFacts)
	mux.HandleFunc("PUT /kind/{kind}", c.setArrKindEnabled)
	mux.HandleFunc("PUT /{connection}", c.saveArrIntegration)
	mux.HandleFunc("DELETE /{connection}", c.saveArrIntegration)
	return mux
}

func (a *App) arrConnection(source string) (config.ArrIntegration, bool) {
	id := strings.TrimPrefix(source, core.ArrCatalogueSourcePrefix)
	for _, row := range a.cfg.Read().ArrIntegrations {
		if row.ID == id && !row.Disabled {
			return row, true
		}
	}
	return config.ArrIntegration{}, false
}

type arrIntegrationDTO struct {
	config.ArrIntegration
	arrLiveStatus
	RealFiles *arrFileStatus `json:"realFiles,omitempty"`
	ReadOnly  bool           `json:"readOnly,omitempty"`
}

func maskedArr(cfg config.Config, row config.ArrIntegration) arrIntegrationDTO {
	row.APIKey = admin.RedactedSecret
	return arrIntegrationDTO{ArrIntegration: row, ReadOnly: slices.Contains(cfg.SourceFileLocks().ArrIntegrations, row.ID)}
}

func (c *librariesConsole) listArrIntegrations(w http.ResponseWriter, r *http.Request) {
	cfg := c.app.cfg.Read()
	out := make([]arrIntegrationDTO, 0, len(cfg.ArrIntegrations))
	for _, row := range cfg.ArrIntegrations {
		dto := maskedArr(cfg, row)
		dto.arrLiveStatus = c.app.arrLiveStatus(r.Context(), row)
		dto.RealFiles = c.app.arrFileChecks.status(row)
		out = append(out, dto)
	}
	libJSON(w, http.StatusOK, out)
}

// arrDraft keeps an existing credential only when the destination stays put.
func arrDraft(cfg config.Config, id string, row config.ArrIntegration) (config.ArrIntegration, error) {
	row.ID = id
	for _, saved := range cfg.ArrIntegrations {
		if saved.ID != id {
			continue
		}
		if row.Kind != saved.Kind {
			return row, errors.New("The connection type cannot be changed")
		}
		if row.APIKey == "" || row.APIKey == admin.RedactedSecret {
			if strings.TrimRight(strings.TrimSpace(row.URL), "/") == saved.URL {
				row.APIKey = saved.APIKey
			}
		}
		break
	}
	err := row.Normalize()
	return row, err
}

func (c *librariesConsole) testArrIntegration(w http.ResponseWriter, r *http.Request) {
	var row config.ArrIntegration
	if !decodeLibBody(w, r, &row) {
		return
	}
	id := row.ID
	if id == "" {
		id = "test"
	}
	row, err := arrDraft(c.app.cfg.Read(), id, row)
	if err != nil {
		libError(w, http.StatusBadRequest, err.Error())
		return
	}
	count, err := collections.TestArr(r.Context(), row)
	if err != nil {
		libError(w, http.StatusBadGateway, err.Error())
		return
	}
	libJSON(w, http.StatusOK, map[string]int{"count": count})
}

type arrEditError struct{ message string }

func (e arrEditError) Error() string { return e.message }

func (c *librariesConsole) saveArrIntegration(w http.ResponseWriter, r *http.Request) {
	var draft config.ArrIntegration
	if r.Method != http.MethodDelete && !decodeLibBody(w, r, &draft) {
		return
	}
	a := c.app
	id := r.PathValue("connection")
	creating := r.Method == http.MethodPost
	if creating {
		id = uuid.NewString()
	}
	a.arrMu.Lock()
	defer a.arrMu.Unlock()
	var saved, unregistered config.ArrIntegration
	cfg := a.cfg.Read()
	for _, old := range cfg.ArrIntegrations {
		if old.ID != id || slices.Contains(cfg.SourceFileLocks().ArrIntegrations, id) {
			continue
		}
		remove := r.Method == http.MethodDelete && old.Mode == "full"
		if r.Method != http.MethodDelete {
			next, err := arrDraft(cfg, id, draft)
			if err != nil {
				libError(w, http.StatusBadRequest, err.Error())
				return
			}
			remove = old.Mode == "full" && (next.Mode != "full" || old.URL != next.URL || (arrCallback(old) != "" && arrCallback(next) == ""))
		}
		if remove {
			if err := a.removeArrWebhook(r.Context(), old); err != nil {
				libError(w, http.StatusBadGateway, err.Error())
				return
			}
			unregistered = old
		}
		break
	}
	err := a.cfg.Update(func(cfg *config.Config) error {
		if slices.Contains(cfg.SourceFileLocks().ArrIntegrations, id) {
			return arrEditError{"This connection is managed by the server configuration"}
		}
		i := slices.IndexFunc(cfg.ArrIntegrations, func(row config.ArrIntegration) bool { return row.ID == id })
		if !creating && i < 0 {
			return arrEditError{"This connection no longer exists"}
		}
		if r.Method == http.MethodDelete {
			cfg.ArrIntegrations = slices.Delete(cfg.ArrIntegrations, i, i+1)
			return nil
		}
		var err error
		saved, err = arrDraft(*cfg, id, draft)
		if err != nil {
			return arrEditError{err.Error()}
		}
		if creating {
			saved.Disabled = false
			cfg.ArrIntegrations = append(cfg.ArrIntegrations, saved)
		} else {
			saved.Disabled = cfg.ArrIntegrations[i].Disabled
			cfg.ArrIntegrations[i] = saved
		}
		return nil
	})
	if err != nil && unregistered.ID != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		a.registerArrWebhook(ctx, unregistered)
		cancel()
	}
	var invalid arrEditError
	switch {
	case errors.As(err, &invalid):
		libError(w, http.StatusBadRequest, invalid.Error())
	case err != nil:
		libError(w, http.StatusInternalServerError, "Could not save the connection")
	case r.Method == http.MethodDelete:
		a.arrFileChecks.clear(id)
		w.WriteHeader(http.StatusNoContent)
	default:
		if !saved.Disabled {
			if err := a.queueCatalogueSync(r.Context(), core.ArrCatalogueSourcePrefix+id); err != nil {
				a.log.Warn("could not schedule Arr connection refresh", "err", err)
			}
		}
		a.registerArrWebhook(r.Context(), saved)
		dto := maskedArr(a.cfg.Read(), saved)
		dto.arrLiveStatus = a.arrLiveStatus(r.Context(), saved)
		dto.RealFiles = a.arrFileChecks.status(saved)
		libJSON(w, http.StatusOK, dto)
	}
}

// setArrKindEnabled pauses or resumes all saved instances without changing
// credentials, membership, or the IDs stored in libraries.
func (c *librariesConsole) setArrKindEnabled(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind != "radarr" && kind != "sonarr" {
		libError(w, http.StatusBadRequest, "Choose Radarr or Sonarr")
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeLibBody(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		libError(w, http.StatusBadRequest, "Choose whether to enable the integration")
		return
	}
	a := c.app
	a.arrMu.Lock()
	defer a.arrMu.Unlock()
	var resumed []string
	err := a.cfg.Update(func(cfg *config.Config) error {
		resumed = nil
		locks := cfg.SourceFileLocks().ArrIntegrations
		found := false
		for i := range cfg.ArrIntegrations {
			row := &cfg.ArrIntegrations[i]
			if row.Kind != kind {
				continue
			}
			found = true
			if slices.Contains(locks, row.ID) {
				return arrEditError{"This connection is managed by the server configuration"}
			}
			if row.Disabled && *body.Enabled {
				resumed = append(resumed, row.ID)
			}
			row.Disabled = !*body.Enabled
		}
		if !found {
			return arrEditError{"This connection no longer exists"}
		}
		return nil
	})
	var invalid arrEditError
	switch {
	case errors.As(err, &invalid):
		libError(w, http.StatusBadRequest, invalid.Error())
	case err != nil:
		libError(w, http.StatusInternalServerError, "Could not save the connection")
	default:
		for _, id := range resumed {
			if err := a.queueCatalogueSync(r.Context(), core.ArrCatalogueSourcePrefix+id); err != nil {
				a.log.Warn("could not schedule Arr connection refresh", "err", err)
			}
		}
		c.listArrIntegrations(w, r)
	}
}

func (a *App) requestArrSync(w http.ResponseWriter, r *http.Request, id string) {
	if _, ok := a.arrConnection(id); !ok {
		libError(w, http.StatusConflict, "This connection no longer exists")
		return
	}
	if err := a.queueCatalogueSync(r.Context(), id); err != nil {
		libError(w, http.StatusInternalServerError, "Could not schedule a refresh")
		return
	}
	libJSON(w, http.StatusAccepted, map[string]bool{"running": true})
}
