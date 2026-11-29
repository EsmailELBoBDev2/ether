package plugins

import (
	"context"
	"encoding/json"
	"errors"
)

var errInvalidStoredSettings = errors.New("invalid stored settings document")

const settingsQuarantineReason = "settings_quarantined"

func (m *Manager) settingsQuarantined(id string) bool {
	_, blocked := m.settingsQuarantine.Load(id)
	return blocked
}

func (m *Manager) effectiveRecord(r Record) Record {
	if m.settingsQuarantined(r.ID) {
		r.Enabled = false
	}
	return r
}

// PrepareSettings migrates saved credentials before any runtime or adapter
// can use them. Applications that wire adapters before Start call it first.
func (m *Manager) PrepareSettings(ctx context.Context) error {
	m.settingsPrepareOnce.Do(func() {
		recs, err := m.store.list(ctx)
		if err != nil {
			m.settingsPrepareErr = err
			return
		}
		for _, r := range recs {
			if err := m.store.migrateSettingsSecrets(ctx, r); err != nil {
				m.settingsQuarantine.Store(r.ID, !errors.Is(err, errInvalidStoredSettings))
				m.log.Error("plugins: saved settings could not be prepared", "plugin", r.ID, "err", err)
			}
		}
		m.settingsPrepareErr = ctx.Err()
	})
	return m.settingsPrepareErr
}

// retryPluginSettings runs only for quarantined plugins. A cluster invalidation
// can also indicate that the owner repaired a damaged document on another node.
func (m *Manager) retryPluginSettings(ctx context.Context, id string, transientOnly bool) (Record, bool) {
	if !m.settingsQuarantined(id) {
		return Record{}, false
	}
	lock := m.notificationLock(id)
	lock.Lock()
	defer lock.Unlock()
	retry, blocked := m.settingsQuarantine.Load(id)
	if !blocked || (transientOnly && !retry.(bool)) {
		return Record{}, false
	}
	r, err := m.store.record(ctx, id)
	if errors.Is(err, ErrNotFound) {
		m.settingsQuarantine.Delete(id)
	}
	if err != nil {
		return Record{}, false
	}
	if err := m.store.migrateSettingsSecrets(ctx, r); err != nil {
		if errors.Is(err, errInvalidStoredSettings) {
			m.settingsQuarantine.Store(id, false)
			m.log.Error("plugins: saved settings are damaged", "plugin", id)
		}
		return Record{}, false
	}
	m.settingsQuarantine.Delete(id)
	return r, true
}

// ownerSettings preserves the readable portions of a quarantined row so the
// normal settings form can replace damaged data without displaying raw values.
func (m *Manager) ownerSettings(ctx context.Context, rec Record) (settingsRow, error) {
	if !m.settingsQuarantined(rec.ID) {
		return m.store.settings(ctx, rec.ID)
	}
	doc, err := m.store.readSettings(ctx, rec.ID)
	if err != nil {
		return settingsRow{}, err
	}
	var row settingsRow
	if json.Unmarshal([]byte(doc.settings), &row.Settings) != nil {
		row.Settings = nil
	}
	if json.Unmarshal([]byte(doc.secrets), &row.Secrets) != nil || row.Secrets == nil {
		row.Secrets = map[string]string{}
	}
	if json.Unmarshal([]byte(doc.strings), &row.Strings) != nil {
		row.Strings = nil
	}
	if json.Valid([]byte(doc.schema)) {
		row.Schema = json.RawMessage(doc.schema)
	} else if rec.Manifest.Ether != nil {
		row.Schema = rec.Manifest.Ether.Settings
		if ref := settingsRef(row.Schema); ref != "" {
			schema, ok := m.store.file(ctx, rec.ID, rec.Version, ref)
			if !ok {
				return settingsRow{}, errInvalidStoredSettings
			}
			row.Schema = schema
		}
		if err := LintSettingsSchema(row.Schema); err != nil {
			return settingsRow{}, errInvalidStoredSettings
		}
	}
	return row, nil
}
