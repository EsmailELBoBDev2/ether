package config

// Media delivery modes for direct-play file requests.
const (
	DeliveryRelay    = "relay"
	DeliveryAuto     = "auto"
	DeliveryRedirect = "redirect"
)

func (s Server) DirectMediaEnabled() bool {
	return s.MediaDelivery == DeliveryAuto || s.MediaDelivery == DeliveryRedirect
}

// migrateMediaDelivery moves a saved choice out of the Plex section.
func migrateMediaDelivery(doc map[string]any) bool {
	plex, _ := doc["plex"].(map[string]any)
	value, ok := plex["delivery"]
	if !ok {
		return false
	}
	delete(plex, "delivery")
	mode, _ := value.(string)
	if mode != DeliveryRelay && mode != DeliveryRedirect {
		return true
	}
	server, _ := doc["server"].(map[string]any)
	if server == nil {
		server = make(map[string]any)
		doc["server"] = server
	}
	if _, configured := server["mediaDelivery"]; !configured {
		server["mediaDelivery"] = value
	}
	return true
}
