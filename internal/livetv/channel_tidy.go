package livetv

import (
	"bytes"
	"encoding/json"
	"errors"
)

// ChannelTidy records automatic changes separately from owner edits.
// A nil value is the ordinary imported channel.
type ChannelTidy struct {
	DisplayName  string `json:"displayName,omitempty"`
	Heading      bool   `json:"heading,omitempty"`
	CleanName    bool   `json:"cleanName,omitempty"`
	CleanLogo    bool   `json:"cleanLogo,omitempty"`
	KeepOriginal bool   `json:"keepOriginal,omitempty"`
}

func automaticName(t *ChannelTidy) bool { return t != nil && t.CleanName }

// A cosmetic change must not move a channel between rule-based groups, which
// can carry different viewer rights, age ratings and app settings.
func groupRuleName(name, provider string, t *ChannelTidy) string {
	if automaticName(t) && provider != "" {
		return provider
	}
	return name
}

func preserveTidyEdit(c *Channel, old Channel, renamed bool) {
	if old.Tidy == nil {
		return
	}
	t := *old.Tidy
	if renamed {
		t.CleanName, t.Heading = false, false
		if c.Name == old.sourceName() {
			t.KeepOriginal = true
		}
	}
	if c.Logo != old.Logo {
		t.CleanLogo = false
	}
	c.Tidy = t.sparse()
}
func (t ChannelTidy) sparse() *ChannelTidy {
	if t == (ChannelTidy{}) {
		return nil
	}
	return &t
}

// Older servers interpret a nonempty ProviderName as a permanent owner
// override. Keep their two fields unchanged and store automatic text only
// in the optional extension. Never mutate a cached channel's nested state.
func storedTidyChannel(c Channel) Channel {
	if automaticName(c.Tidy) && c.ProviderName != "" {
		t := *c.Tidy
		t.DisplayName, c.Name, c.ProviderName = c.Name, c.ProviderName, ""
		c.Tidy = &t
	}
	return c
}

func projectTidyName(name, provider *string, t *ChannelTidy) {
	if t == nil || t.DisplayName == "" {
		return
	}
	if t.CleanName && *provider == "" {
		*name, *provider = t.DisplayName, *name
	} else {
		// A legacy server edited the name without removing the extension.
		t.CleanName = false
	}
	t.DisplayName = ""
}

func unmarshalStoredChannel(raw []byte, c *Channel) error {
	if err := json.Unmarshal(raw, c); err != nil {
		return err
	}
	projectTidyName(&c.Name, &c.ProviderName, c.Tidy)
	return nil
}

// Merge top-level editor changes onto a fresh row. An absent property
// stays untouched, null clears a field, and lists are replaced as units.
// The caller checks this row's revision again under the channel writer.
func patchImportedChannel(current Channel, changes map[string]json.RawMessage) (Channel, error) {
	if current.Kind != "iptv" || current.SourceID == "" {
		return Channel{}, errors.New("choose an imported channel")
	}
	data, err := json.Marshal(current)
	if err != nil {
		return Channel{}, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(data, &fields); err != nil {
		return Channel{}, err
	}
	for k, v := range changes {
		switch k {
		case "tidy", "id", "sourceId", "kind", "providerName":
			continue
		}
		fields[k] = v
	}
	data, err = json.Marshal(fields)
	if err != nil {
		return Channel{}, err
	}
	var c Channel
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(&c); err != nil {
		return Channel{}, err
	}
	return c, nil
}
