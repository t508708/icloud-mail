package domain

import "time"

type AppleStoreSecrets struct {
	DSID          string             `json:"dsid"`
	PasswordToken string             `json:"password_token"`
	Cookies       []AppleStoreCookie `json:"cookies"`
}

type AppleStoreCookie struct {
	Name    string    `json:"name"`
	Value   string    `json:"value"`
	Domain  string    `json:"domain,omitempty"`
	Origin  string    `json:"origin,omitempty"`
	Path    string    `json:"path,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
}
