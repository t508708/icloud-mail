package httpserver

import "strings"

// Return only known module names; arbitrary source paths stay inside the log store.
func adminAPIApplicationLogSource(source string) string {
	parts := strings.Split(strings.ReplaceAll(strings.TrimSpace(source), `\`, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		switch parts[i] {
		case "apple", "applefamily", "applenative", "applog", "autocreate",
			"autologincode", "config", "deviceruntime", "domain", "events",
			"hmesync", "httpserver", "mail", "netproxy", "publicimap", "secure",
			"service", "statuspage", "store", "syncer", "webhook":
			return parts[i]
		}
	}
	return "application"
}
