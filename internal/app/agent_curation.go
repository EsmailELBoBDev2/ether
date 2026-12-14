package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/agent/tools"
	"github.com/braedonsaunders/ether/internal/core"
)

// curationRequest uses the actual console handlers and audit middleware
// within the approved owner request, without opening a network connection.
func (a *App) curationRequest(ctx context.Context, method, path, match string, body, out any) error {
	if a.adminRoutes == nil {
		return core.ErrNotAvailable
	}
	var raw []byte
	if body != nil {
		var err error
		raw, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Ether-Request", "1")
	if match != "" {
		r.Header.Set("If-Match", match)
	}
	w := httptest.NewRecorder()
	a.adminRoutes.DispatchOwnerAPI(w, r)
	if w.Code >= 400 {
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(w.Body.Bytes(), &failure) == nil && failure.Error.Message != "" && w.Code < 500 {
			return tools.Userf("%s", failure.Error.Message)
		}
		return fmt.Errorf("console request failed with status %d", w.Code)
	}
	if out != nil {
		return json.Unmarshal(w.Body.Bytes(), out)
	}
	return nil
}

func viewerCurationPath(id int64, action string) string {
	return "/api/viewers/" + strconv.FormatInt(id, 10) + "/" + action
}

func pageCurationPath(key core.PageKey) string {
	return "/api/pages/" + url.PathEscape(admin.PageKeyPath(key))
}

func (ps *appPageService) SavePage(ctx context.Context, p core.RowPage) (core.RowPage, error) {
	return ps.save(ctx, pageCurationPath(p.Key), p)
}

func (ps *appPageService) SavePageVariant(ctx context.Context, p core.RowPage, viewer int64) (core.RowPage, error) {
	return ps.save(ctx, pageCurationPath(p.Key)+"?variant="+strconv.FormatInt(viewer, 10), p)
}

func (ps *appPageService) save(ctx context.Context, path string, p core.RowPage) (core.RowPage, error) {
	var doc core.PageDocument
	err := ps.a.curationRequest(ctx, http.MethodPut, path, strconv.FormatInt(p.Revision, 10), p, &doc)
	return doc.Page, err
}

func (ps *appPageService) ResetPage(ctx context.Context, key core.PageKey) error {
	return ps.a.curationRequest(ctx, http.MethodDelete, pageCurationPath(key), "", nil, nil)
}

func (ps *appPageService) CreatePageCollection(ctx context.Context, spec core.CollectionSpec) (*core.CollectionSpec, error) {
	var saved core.CollectionSpec
	err := ps.a.curationRequest(ctx, http.MethodPost, "/api/collections", "", spec, &saved)
	return &saved, err
}

func (ps *appPageService) DeletePageCollection(ctx context.Context, id string) error {
	return ps.a.curationRequest(ctx, http.MethodDelete, "/api/collections/"+url.PathEscape(id), "", nil, nil)
}

func (ps *appPageService) ResetPageAt(ctx context.Context, key core.PageKey, revision int64) error {
	return ps.a.curationRequest(ctx, http.MethodDelete, pageCurationPath(key), strconv.FormatInt(revision, 10), nil, nil)
}

func (ps *appPageService) RemoveUnusedPageCollection(ctx context.Context, created core.CollectionSpec) bool {
	return created.UpdatedAt != nil && ps.a.curationRequest(ctx, http.MethodDelete,
		"/api/collections/"+url.PathEscape(created.ID)+"?unused=1", created.UpdatedAt.UTC().Format(time.RFC3339Nano), nil, nil) == nil
}

func (vs *appViewerService) PreferredLanguages(ctx context.Context, id int64) ([]string, error) {
	if vs.a.personalize == nil {
		return nil, core.ErrNotAvailable
	}
	return vs.a.personalize.PreferredLanguages(ctx, id)
}

func (vs *appViewerService) SetPreferredLanguages(ctx context.Context, id int64, languages []string) ([]string, error) {
	var out struct {
		Languages []string `json:"languages"`
	}
	err := vs.a.curationRequest(ctx, http.MethodPut, viewerCurationPath(id, "recommendation-languages"),
		tools.SettingMatch(ctx), map[string]any{"languages": languages}, &out)
	return out.Languages, err
}

func (ps *appPageService) NormalizePage(ctx context.Context, p core.RowPage) (core.RowPage, error) {
	return ps.a.personalize.NormalizePage(ctx, p)
}
