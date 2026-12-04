package collections

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/braedonsaunders/ether/internal/config"
)

type ArrDownloadField struct {
	Name  string `json:"name"`
	Value any    `json:"value"`
}

type ArrDownloadClient struct {
	ID                       int                `json:"id,omitempty"`
	Name                     string             `json:"name"`
	Implementation           string             `json:"implementation"`
	ConfigContract           string             `json:"configContract"`
	Priority                 int                `json:"priority"`
	Enable                   bool               `json:"enable"`
	RemoveCompletedDownloads bool               `json:"removeCompletedDownloads"`
	RemoveFailedDownloads    bool               `json:"removeFailedDownloads"`
	Fields                   []ArrDownloadField `json:"fields"`
}

// SyncArrDownloadClients identifies clients by their per-installation name
// and implementation. A similarly named owner-created client is untouched.
func SyncArrDownloadClients(ctx context.Context, row config.ArrIntegration, managed []ArrDownloadClient, ids *[2]int, enabled bool, useUsenet bool) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	const maxResponse = 2 << 20
	endpoint := row.URL + "/api/v3/downloadclient"
	data, err := arrRequest(ctx, row, http.MethodGet, endpoint, nil, maxResponse)
	if err != nil {
		return err
	}
	var existing []ArrDownloadClient
	if err := json.Unmarshal(data, &existing); err != nil || existing == nil {
		return errors.New("Invalid download client list")
	}
	var errs []error
	for i, want := range managed {
		for _, found := range existing {
			if ownsArrDownloadClient(found, want, ids[i]) {
				if want.ID != 0 || found.ID <= 0 {
					return errors.New("The download client name is ambiguous")
				}
				want.ID = found.ID
			}
		}
		ids[i] = want.ID
		foundURL := endpoint + "/" + strconv.Itoa(want.ID)
		if !enabled || want.Implementation == "Sabnzbd" && !useUsenet {
			if want.ID != 0 {
				_, err := arrRequest(ctx, row, http.MethodDelete, foundURL, nil, maxResponse)
				errs = append(errs, err)
				if err == nil {
					ids[i] = 0
				}
			}
			continue
		}

		if _, err := arrRequest(ctx, row, http.MethodPost, endpoint+"/test", want, maxResponse); err != nil {
			errs = append(errs, err)
			continue
		}
		method, target := http.MethodPost, endpoint
		if want.ID != 0 {
			method, target = http.MethodPut, foundURL
		}
		data, err := arrRequest(ctx, row, method, target, want, maxResponse)
		if err == nil && want.ID == 0 {
			var created ArrDownloadClient
			if json.Unmarshal(data, &created) != nil || created.ID <= 0 {
				err = errors.New("The arr did not return the registered download client ID")
			} else {
				ids[i] = created.ID
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func ownsArrDownloadClient(found, want ArrDownloadClient, id int) bool {
	if found.Implementation != want.Implementation {
		return false
	}
	if found.Name == want.Name {
		return true
	}
	if id <= 0 || found.ID != id {
		return false
	}
	for _, actual := range found.Fields {
		if actual.Name != "urlBase" {
			continue
		}
		for _, expected := range want.Fields {
			if expected.Name == "urlBase" {
				return actual.Value == expected.Value
			}
		}
	}
	return false
}
